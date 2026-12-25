package voicemail

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"vectorcore-tas/internal/mixer"
)

// Texts are the recordings the server needs, each a file <name>.wav, and what
// they should say. The numbers come on top of them (numberNames).
var Texts = map[string]string{
	"greeting":           "The person you are calling is not available. Please leave a message after the tone. When you are done, hang up or press pound.",
	"mailbox-full":       "The mailbox is full. No message can be left. Goodbye.",
	"message-saved":      "Your message was saved. Goodbye.",
	"message-too-short":  "No message was recorded. Goodbye.",
	"you-have":           "You have",
	"new-message":        "new message",
	"new-messages":       "new messages",
	"and":                "and",
	"saved-message":      "saved message",
	"saved-messages":     "saved messages",
	"no-messages":        "You have no messages.",
	"listen-new":         "To hear your new messages, press 1.",
	"listen-saved":       "To hear your saved messages, press 2.",
	"main-menu":          "For your greeting and PIN, press 0.",
	"message-from":       "Message from",
	"unknown-caller":     "an unknown number.",
	"message-menu":       "To hear the message again, press 1. To save it and go on, press 2. To delete it, press 3. For the message before, press star. For your greeting and PIN, press 0.",
	"message-deleted":    "Deleted.",
	"no-more-messages":   "No more messages.",
	"settings-menu":      "To hear your greeting, press 1. To record a new one, press 2. To go back to the standard greeting, press 3. To set your PIN, press 4. For the main menu, press star.",
	"record-greeting":    "Record your greeting after the tone. When you are done, press pound.",
	"greeting-saved":     "Your greeting was saved.",
	"greeting-not-saved": "Your greeting was not changed.",
	"greeting-standard":  "Callers now hear the standard greeting.",
	"enter-mailbox":      "Enter your phone number, then press pound.",
	"enter-pin":          "Enter your PIN, then press pound.",
	"wrong-pin":          "That was not right.",
	"new-pin":            "Enter a new PIN, then press pound.",
	"repeat-pin":         "Enter it again, then press pound.",
	"pin-saved":          "Your PIN was saved.",
	"pin-not-saved":      "Your PIN was not changed. It must have the right length, and be the same both times.",
	"error":              "That is not possible now. Please try again later.",
	"goodbye":            "Goodbye.",
}

// Prompts are the recordings by name.
type Prompts map[string]mixer.Clip

// numberNames are the recordings of numbers: 0 to 19, and the tens to 90.
func numberNames() (out []string) {
	for n := range 20 {
		out = append(out, strconv.Itoa(n))
	}
	for n := 20; n < 100; n += 10 {
		out = append(out, strconv.Itoa(n))
	}
	return out
}

// spokenCount names the recordings that say how many: 42 is 40 and 2. From 100 on
// each digit is said.
func spokenCount(n int) []string {
	switch {
	case n < 20 || n < 100 && n%10 == 0:
		return []string{strconv.Itoa(n)}
	case n < 100:
		return []string{strconv.Itoa(n - n%10), strconv.Itoa(n % 10)}
	}
	return strings.Split(strconv.Itoa(n), "")
}

// PromptNames lists every name.
func PromptNames() []string {
	var out []string
	for k := range Texts {
		out = append(out, k)
	}
	out = append(out, numberNames()...)
	slices.Sort(out)
	return out
}

// ReadPrompts reads the recordings of a directory.
func ReadPrompts(dir string) (Prompts, error) {
	p := Prompts{}
	var missing []string
	var errs []error
	for _, n := range PromptNames() {
		b, err := os.ReadFile(filepath.Join(dir, n+".wav"))
		if errors.Is(err, os.ErrNotExist) {
			missing = append(missing, n+".wav")
			continue
		}
		if err == nil {
			p[n], err = mixer.ParseWAV(b)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s.wav: %w", n, err))
		}
	}
	if missing != nil {
		errs = append(errs, fmt.Errorf("%s: missing recordings: %s (docs/voicemail.md has the texts)", dir, strings.Join(missing, ", ")))
	}
	return p, errors.Join(errs...)
}

// Validate reports what is missing.
func (p Prompts) Validate() error {
	var missing []string
	for _, n := range PromptNames() {
		if len(p[n]) == 0 {
			missing = append(missing, n)
		}
	}
	if missing != nil {
		return fmt.Errorf("missing recordings: %s", strings.Join(missing, ", "))
	}
	return nil
}

func (p Prompts) clips(names ...string) (out []mixer.Clip) {
	for _, n := range names {
		out = append(out, p[n])
	}
	return out
}

// tone is what callers speak after: half a second of 1000 Hz, faded in and out.
var tone = func() mixer.Clip {
	c := make(mixer.Clip, mixer.SampleRate/2)
	fade := float64(mixer.SampleRate / 100)
	for i := range c {
		level := min(1, float64(i)/fade, float64(len(c)-i)/fade)
		c[i] = int16(8000 * level * math.Sin(2*math.Pi*1000*float64(i)/float64(mixer.SampleRate)))
	}
	return c
}()
