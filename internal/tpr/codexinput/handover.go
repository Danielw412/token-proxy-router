package codexinput

import (
	"context"

	"github.com/gin-gonic/gin"
)

const contextKey = "tpr_codex_input"

// Keep parses the body of the request c serves and keeps the result for Take. It
// reports whether Parse vouches for the body, which includes that every tool output
// names its call.
func Keep(c *gin.Context, body []byte) bool {
	b := Parse(body)
	if b != nil && c != nil {
		c.Set(contextKey, b)
	}
	return b != nil
}

// Take returns Parse(body). It uses what Keep left in the request behind ctx when
// that was parsed from the same bytes. The caller owns the result: it is handed out
// once, so a retry of the request parses again.
func Take(ctx context.Context, body []byte) *Body {
	if c, ok := ctx.Value("gin").(*gin.Context); ok && c != nil {
		v, _ := c.Get(contextKey)
		// The bytes decide, not where they are. For the same slice the runtime answers
		// without reading them.
		if b, _ := v.(*Body); b != nil && b.body == view(body) {
			c.Set(contextKey, nil)
			return b
		}
	}
	return Parse(body)
}

// Drop forgets what Keep left, so that a long reply does not hold on to the body.
func Drop(c *gin.Context) {
	if v, _ := c.Get(contextKey); v != nil {
		c.Set(contextKey, nil)
	}
}
