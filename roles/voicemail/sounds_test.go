package voicemail

import (
	"testing"
	"time"
)

// The recordings that come with the server (sounds/) are complete and readable.
func TestSounds(t *testing.T) {
	p, err := ReadPrompts("../../sounds/en-us-callie/voicemail")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Validate(); err != nil {
		t.Error(err)
	}
	for n, c := range p {
		if d := c.Duration(); d < 300*time.Millisecond || d > 20*time.Second {
			t.Errorf("%s: %s", n, d)
		}
	}
}
