package helps

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/MoeForge/moego/ojson"
)

func tprTestDoc(items, size, edits int) *ojson.Doc {
	var b strings.Builder
	b.WriteString(` {"model":"m","input":[`)
	for i := range items {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":` + strconv.Itoa(i) + `,"text":"` + strings.Repeat("x", size) + `"}`)
	}
	b.WriteString(`]} `)
	doc := ojson.NewDoc([]byte(b.String()))
	for i := range edits {
		_ = doc.Set("input."+strconv.Itoa(i*3%max(items, 1))+".id", strings.Repeat("e", i))
	}
	return doc
}

// The coroutine body returns what the pipe body returns, however it is read.
func TestTPRDocBodyMatchesPipeBody(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, doc := range []*ojson.Doc{tprTestDoc(0, 0, 0), tprTestDoc(1, 10, 0), tprTestDoc(3, 5000, 1), tprTestDoc(200, 300, 40), tprTestDoc(20, 70000, 7)} {
		want, err := io.ReadAll(&ojsonDocReadCloser{doc: doc})
		if err != nil || !bytes.Equal(want, doc.Bytes()) {
			t.Fatalf("pipe body: %v", err)
		}
		if err = iotest.TestReader(newTPRDocBody(doc), want); err != nil {
			t.Fatal(err)
		}
		for range 20 {
			body := newTPRDocBody(doc)
			var got []byte
			for {
				p := make([]byte, 1+r.Intn(40000))
				n, errRead := body.Read(p)
				got = append(got, p[:n]...)
				if errRead == io.EOF {
					break
				}
				if errRead != nil {
					t.Fatal(errRead)
				}
			}
			if n, errRead := body.Read(make([]byte, 1)); n != 0 || errRead != io.EOF {
				t.Fatalf("read past the end = %d, %v", n, errRead)
			}
			if errClose := body.Close(); errClose != nil || !bytes.Equal(got, want) {
				t.Fatalf("got %d bytes, want %d, close: %v", len(got), len(want), errClose)
			}
		}
		// WriteTo from the start, after a partial read, and a second time.
		for _, skip := range []int64{0, 1, 100} {
			body := newTPRDocBody(doc)
			var got bytes.Buffer
			if _, err = io.CopyN(&got, struct{ io.Reader }{body}, min(skip, int64(len(want)))); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err = body.(io.WriterTo).WriteTo(&got); err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Fatalf("WriteTo after %d bytes differs", skip)
			}
		}
	}
	if newTPRDocBody(nil) != newTPRDocBody(ojson.NewDoc(nil)) {
		t.Fatal("an empty doc must give http.NoBody")
	}
}

func TestTPRDocBodyCloseWhileReading(t *testing.T) {
	doc := tprTestDoc(400, 2000, 20)
	for i := range 50 {
		body := newTPRDocBody(doc)
		var wg sync.WaitGroup
		wg.Go(func() {
			p := make([]byte, 700)
			for {
				if _, err := body.Read(p); err != nil {
					if err != io.EOF && !errors.Is(err, io.ErrClosedPipe) {
						t.Errorf("read: %v", err)
					}
					return
				}
			}
		})
		for range i {
			_, _ = body.Read(make([]byte, 100))
		}
		_ = body.Close()
		wg.Wait()
		if _, err := body.Read(make([]byte, 1)); err != io.ErrClosedPipe {
			t.Fatalf("read after close = %v", err)
		}
	}
}

func BenchmarkTPRDocBody(b *testing.B) {
	doc := tprTestDoc(400, 1500, 40)
	p := make([]byte, 32<<10)
	for name, open := range map[string]func() io.ReadCloser{
		"pipe":      func() io.ReadCloser { return &ojsonDocReadCloser{doc: doc} },
		"coroutine": func() io.ReadCloser { return newTPRDocBody(doc) },
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(doc.Len()))
			for b.Loop() {
				body := open()
				for {
					if _, err := body.Read(p); err != nil {
						break
					}
				}
				_ = body.Close()
			}
		})
	}
}
