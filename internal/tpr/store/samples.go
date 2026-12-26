package store

import (
	"bytes"
	"encoding/json"
	"sort"
	"time"

	bolt "go.etcd.io/bbolt"
)

// WindowSample is one quota window at one moment. Remaining is percent left.
type WindowSample struct {
	Remaining float64   `json:"r"`
	ResetAt   time.Time `json:"-"`
	Reset     int64     `json:"t,omitempty"`
}

// Sample is one recorded quota reading of one account.
type Sample struct {
	Hourly bool          `json:"-"` // The last observation in the hour starting at At.
	At     time.Time     `json:"-"`
	Short  *WindowSample `json:"s,omitempty"`
	Long   *WindowSample `json:"l,omitempty"`
	Source string        `json:"o,omitempty"` // "response" or "poll"
	Plan   string        `json:"p,omitempty"`
}

func seriesName(provider, account string) []byte {
	return []byte(provider + "\x00" + account)
}

func encodeSample(s Sample) ([]byte, error) {
	for _, w := range []*WindowSample{s.Short, s.Long} {
		if w != nil && !w.ResetAt.IsZero() {
			w.Reset = w.ResetAt.Unix()
		}
	}
	return json.Marshal(s)
}

func decodeSample(at time.Time, raw []byte) (Sample, bool) {
	var s Sample
	if err := json.Unmarshal(raw, &s); err != nil {
		return Sample{}, false
	}
	s.At = at
	for _, w := range []*WindowSample{s.Short, s.Long} {
		if w != nil && w.Reset > 0 {
			w.ResetAt = time.Unix(w.Reset, 0).UTC()
		}
	}
	return s, true
}

// SampleRecord is one sample addressed to an account.
type SampleRecord struct {
	Provider string
	Account  string
	Sample   Sample
}

// AppendSamples writes samples in one transaction.
func (s *Store) AppendSamples(records []SampleRecord) error {
	if len(records) == 0 {
		return nil
	}
	rewritten := false
	err := s.db.Update(func(tx *bolt.Tx) error {
		root := tx.Bucket(bucketSamples)
		for _, rec := range records {
			series, err := root.CreateBucketIfNotExists(seriesName(rec.Provider, rec.Account))
			if err != nil {
				return err
			}
			raw, err := encodeSample(rec.Sample)
			if err != nil {
				return err
			}
			key := timeKey(rec.Sample.At)
			if last, _ := series.Cursor().Last(); last != nil && bytes.Compare(key, last) <= 0 {
				rewritten = true
			}
			if err = series.Put(key, raw); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		if rewritten {
			s.rewrites.Add(1)
		}
		s.samplesGen.Add(1)
	}
	return err
}

func readSeriesRange(tx *bolt.Tx, name, start, end []byte) []Sample {
	var out []Sample
	bucketsRead := 0
	for _, parent := range [][]byte{bucketHourly, bucketSamples} {
		series := tx.Bucket(parent).Bucket(name)
		if series == nil {
			continue
		}
		before := len(out)
		c := series.Cursor()
		for k, v := c.Seek(start); k != nil && (end == nil || bytes.Compare(k, end) <= 0); k, v = c.Next() {
			at, ok := keyTime(k)
			if !ok {
				continue
			}
			if sample, okDecode := decodeSample(at, v); okDecode {
				sample.Hourly = bytes.Equal(parent, bucketHourly)
				out = append(out, sample)
			}
		}
		if len(out) > before {
			bucketsRead++
		}
	}
	if bucketsRead > 1 {
		sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	}
	if out == nil {
		return []Sample{}
	}
	return out
}

func readFirstSampleAt(tx *bolt.Tx, name []byte) (time.Time, bool) {
	var first time.Time
	found := false
	for _, parent := range [][]byte{bucketHourly, bucketSamples} {
		series := tx.Bucket(parent).Bucket(name)
		if series == nil {
			continue
		}
		if k, _ := series.Cursor().First(); k != nil {
			if at, ok := keyTime(k); ok && (!found || at.Before(first)) {
				first, found = at, true
			}
		}
	}
	return first, found
}

// Samples returns one account's samples in [from, to], oldest first, across the
// hourly and full-detail series.
func (s *Store) Samples(provider, account string, from, to time.Time) ([]Sample, error) {
	var out []Sample
	name := seriesName(provider, account)
	start, end := timeKey(from), timeKey(to)
	err := s.db.View(func(tx *bolt.Tx) error {
		out = readSeriesRange(tx, name, start, end)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PoolSamples reads samples in [from, to] (or all samples from `from` onward when
// `to` is zero) and the earliest recorded timestamp for every account in one
// read transaction.
func (s *Store) PoolSamples(provider string, accounts []string, from, to time.Time) (map[string][]Sample, map[string]time.Time, error) {
	samples := make(map[string][]Sample, len(accounts))
	firstAt := make(map[string]time.Time, len(accounts))
	if len(accounts) == 0 {
		return samples, firstAt, nil
	}
	start := timeKey(from)
	var end []byte
	if !to.IsZero() {
		end = timeKey(to)
	}
	err := s.db.View(func(tx *bolt.Tx) error {
		for _, id := range accounts {
			name := seriesName(provider, id)
			samples[id] = readSeriesRange(tx, name, start, end)
			if first, ok := readFirstSampleAt(tx, name); ok {
				firstAt[id] = first
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return samples, firstAt, nil
}

// FirstSampleAt returns when an account's oldest recorded sample was taken.
func (s *Store) FirstSampleAt(provider, account string) (time.Time, bool, error) {
	var first time.Time
	found := false
	name := seriesName(provider, account)
	err := s.db.View(func(tx *bolt.Tx) error {
		first, found = readFirstSampleAt(tx, name)
		return nil
	})
	return first, found, err
}
