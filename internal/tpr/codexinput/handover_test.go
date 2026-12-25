package codexinput_test

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/codexinput"
)

func TestKeepAndTake(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx := context.WithValue(context.Background(), "gin", c)
	body := []byte(`{"input":[{"role":"user","content":"hi"}]}`)

	if !codexinput.Keep(c, body) {
		t.Fatal("Keep does not vouch for a plain body")
	}
	first := codexinput.Take(ctx, bytes.Clone(body)) // equal bytes elsewhere in memory
	second := codexinput.Take(ctx, body)
	if first == nil || second == nil || &first.Items[0] == &second.Items[0] {
		t.Fatal("a second Take must not share the first one's items")
	}

	codexinput.Keep(c, body)
	other := []byte(`{"input":[{"role":"user","content":"ho"}]}`)
	if got := codexinput.Take(ctx, other); got == nil || got.Input != ojson.GetBytes(other, "input").Raw {
		t.Fatalf("Take returned another body's input: %+v", got)
	}

	if codexinput.Keep(c, []byte(`{"input":"text"}`)) || codexinput.Take(ctx, []byte(`{"input":"text"}`)) != nil {
		t.Fatal("a body without an input array was accepted")
	}
	codexinput.Keep(c, body)
	codexinput.Drop(c)
	for key, value := range c.Keys {
		if value != nil {
			t.Fatalf("Drop left %v", key)
		}
	}
	if codexinput.Take(context.Background(), body) == nil || !codexinput.Keep(nil, body) {
		t.Fatal("both work without a request")
	}
}

func TestSegments(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"model":"m","input":[`)
	for i := range 300 {
		b.WriteString(`{"id":` + strconv.Itoa(i) + `,"text":"` + strings.Repeat("x", i*20) + `"},`)
	}
	b.WriteString(`{}],"tools":[` + strings.Repeat("1,", 9000) + `1]}`)
	parsed := codexinput.Parse([]byte(b.String()))
	doc := ojson.NewDoc(parsed.Lean())
	_ = doc.Set("store", false)
	_ = doc.SetRaw("input", parsed.Input)
	for _, edits := range []int{0, 1, 40} {
		for i := range edits {
			_ = doc.Set("input."+strconv.Itoa(i*7)+".text", "edited")
		}
		s, err := codexinput.Segment(doc, parsed.Input)
		if err != nil || !bytes.Equal(s.Bytes(), doc.Bytes()) {
			t.Fatalf("%d edits: the segments differ from the body: %v", edits, err)
		}
	}
	// Chunks at and around the input's edges.
	input := parsed.Input
	for _, chunk := range []string{"", input, input[:1], input[len(input)-1:], input[3:9], "elsewhere"} {
		s, err := codexinput.Segment(strings.NewReader(chunk), input)
		if err != nil || string(s.Bytes()) != chunk {
			t.Fatalf("segments of %.20q: %v", chunk, err)
		}
	}
	if s, err := codexinput.Segment(ojson.NewDoc([]byte(`{}`)), ""); err != nil || string(s.Bytes()) != `{}` {
		t.Fatalf("segments without an input: %v", err)
	}
	var _ io.Writer = (*codexinput.Segments)(nil)
}
