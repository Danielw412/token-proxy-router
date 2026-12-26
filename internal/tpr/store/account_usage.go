package store

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Workload distinguishes requests whose quota costs may differ.
type Workload struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Tier   string `json:"tier"`
}

// TokenCounts has no overlap: input, output and both cache counts add up to the
// total for every provider. Reasoning is a part of output.
type TokenCounts struct {
	Requests      int64 `json:"requests"`
	Failures      int64 `json:"failures"`
	Input         int64 `json:"input_tokens"`
	Output        int64 `json:"output_tokens"`
	CacheRead     int64 `json:"cache_read_tokens"`
	CacheCreation int64 `json:"cache_creation_tokens"`
	Reasoning     int64 `json:"reasoning_tokens"`
	Total         int64 `json:"total_tokens"`
	DurationMS    int64 `json:"duration_ms"`
}

func (c *TokenCounts) Add(other TokenCounts) {
	c.Requests += other.Requests
	c.Failures += other.Failures
	c.Input += other.Input
	c.Output += other.Output
	c.CacheRead += other.CacheRead
	c.CacheCreation += other.CacheCreation
	c.Reasoning += other.Reasoning
	c.Total += other.Total
	c.DurationMS += other.DurationMS
}

// TokenSplit is a request's tokens by the price they have.
type TokenSplit struct {
	Input          int64 `json:"i,omitempty"` // not cached
	CacheRead      int64 `json:"r,omitempty"`
	CacheWrite     int64 `json:"w,omitempty"` // the shorter cache lifetime
	CacheWriteLong int64 `json:"l,omitempty"`
	Output         int64 `json:"o,omitempty"`
}

func (t *TokenSplit) Add(other TokenSplit) {
	t.Input += other.Input
	t.CacheRead += other.CacheRead
	t.CacheWrite += other.CacheWrite
	t.CacheWriteLong += other.CacheWriteLong
	t.Output += other.Output
}

func (t TokenSplit) Total() int64 {
	return t.Input + t.CacheRead + t.CacheWrite + t.CacheWriteLong + t.Output
}

// UsageCounts is what one row stores. Cost is set when a request is recorded,
// because its price depends on that request's size. Tokens without a price keep
// their split, so that they can be priced once the price is known.
type UsageCounts struct {
	TokenCounts
	CostMicros int64      `json:"cost_micros"` // millionths of a US dollar
	Unpriced   TokenSplit `json:"unpriced,omitzero"`
}

func (c *UsageCounts) Add(other UsageCounts) {
	c.TokenCounts.Add(other.TokenCounts)
	c.CostMicros += other.CostMicros
	c.Unpriced.Add(other.Unpriced)
}

type AccountMinute struct {
	Provider, Account string
	At                time.Time
	Workload
}

type AccountUsage struct {
	AccountMinute
	UsageCounts
}

// Each account has one ordered series. A timestamp prefix lets retention and
// range reads seek once, regardless of the number of models used.
func (s *Store) AddAccountUsage(rows map[AccountMinute]UsageCounts) error {
	if len(rows) == 0 {
		return nil
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		for row, counts := range rows {
			b, err := tx.Bucket(bucketAccountMinutes).CreateBucketIfNotExists(seriesName(row.Provider, row.Account))
			if err != nil {
				return err
			}
			dim, err := json.Marshal(row.Workload)
			if err != nil {
				return err
			}
			if err := addCounts(b, append(timeKey(row.At.Truncate(time.Minute)), dim...), counts); err != nil {
				return err
			}
		}
		return nil
	})
}

func addCounts(b *bolt.Bucket, key []byte, delta UsageCounts) error {
	var counts UsageCounts
	if raw := b.Get(key); raw != nil {
		if err := json.Unmarshal(raw, &counts); err != nil {
			return err
		}
	}
	counts.Add(delta)
	raw, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	return b.Put(key, raw)
}

// FirstAccountUsage is when tracking began, or zero when nothing was recorded yet.
func (s *Store) FirstAccountUsage() (first time.Time, err error) {
	err = s.db.View(func(tx *bolt.Tx) error {
		for _, root := range [][]byte{bucketAccountHours, bucketAccountMinutes} {
			parent := tx.Bucket(root)
			for _, name := range nestedNames(parent) {
				k, _ := parent.Bucket(name).Cursor().First()
				if len(k) < 8 {
					continue
				}
				if at, ok := keyTime(k[:8]); ok && (first.IsZero() || at.Before(first)) {
					first = at
				}
			}
		}
		return nil
	})
	return first, err
}

// AccountUsage includes removed accounts and reads both resolutions in one snapshot.
func (s *Store) AccountUsage(from, to time.Time) ([]AccountUsage, error) {
	var rows []AccountUsage
	err := s.db.View(func(tx *bolt.Tx) error {
		for _, root := range [][]byte{bucketAccountHours, bucketAccountMinutes} {
			parent := tx.Bucket(root)
			for _, name := range nestedNames(parent) {
				provider, account, ok := strings.Cut(string(name), "\x00")
				if !ok {
					continue
				}
				c := parent.Bucket(name).Cursor()
				for k, v := c.Seek(timeKey(from)); k != nil; k, v = c.Next() {
					if len(k) < 8 {
						continue
					}
					at, _ := keyTime(k[:8])
					if at.After(to) {
						break
					}
					row := AccountUsage{AccountMinute: AccountMinute{Provider: provider, Account: account, At: at}}
					if json.Unmarshal(k[8:], &row.Workload) == nil && json.Unmarshal(v, &row.UsageCounts) == nil {
						rows = append(rows, row)
					}
				}
			}
		}
		return nil
	})
	// Late arrivals may put minutes before already compacted hours.
	sort.Slice(rows, func(i, j int) bool { return rows[i].At.Before(rows[j].At) })
	return rows, err
}

// Sum, rather than replace, each workload's minutes. Addition and deletion
// commit together even when a batch ends midway through an hour.
func compactAccountUsage(tx *bolt.Tx, cut []byte, limit int) (int, error) {
	parent := tx.Bucket(bucketAccountMinutes)
	worked := 0
	for _, name := range nestedNames(parent) {
		c := parent.Bucket(name).Cursor()
		for k, v := c.First(); k != nil && bytes.Compare(k, cut) < 0; k, v = c.First() {
			if worked == limit {
				return worked, nil
			}
			var delta UsageCounts
			if len(k) > 8 && json.Unmarshal(v, &delta) == nil {
				target, err := tx.Bucket(bucketAccountHours).CreateBucketIfNotExists(name)
				if err != nil {
					return worked, err
				}
				at, _ := keyTime(k[:8])
				key := append(timeKey(at.Truncate(time.Hour)), k[8:]...)
				if err := addCounts(target, key, delta); err != nil {
					return worked, err
				}
			}
			if err := c.Delete(); err != nil {
				return worked, err
			}
			worked++
		}
	}
	return worked, nil
}
