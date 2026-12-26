package ussd

import "testing"

func FuzzRead(f *testing.F) {
	f.Add([]byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<ussd-data>\n<language>en</language>\n<ussd-string> *135#\n</ussd-string><anyExt><x/></anyExt></ussd-data>"))
	f.Add([]byte("<ussd-data><error-code>1</error-code></ussd-data>"))
	f.Add([]byte("<ussd-data><ussd-string>a&amp;b"))
	f.Fuzz(func(t *testing.T, b []byte) {
		s, err := read(b)
		if err != nil || !printable(s) {
			return
		}
		// What is read can be written and read again.
		if got, err := read(text("en", s)); err != nil || got != s {
			t.Errorf("%q: %q %v", s, got, err)
		}
	})
}

func TestRead(t *testing.T) {
	for in, want := range map[string]string{"<ussd-data><ussd-string>\n *135#\n</ussd-string></ussd-data>": "*135#",
		"<ussd-data><new>1</new><ussd-string>1</ussd-string></ussd-data>": "1"} {
		if got, err := read([]byte(in)); err != nil || got != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "x", "<other/>", "<ussd-data/>", "<ussd-data><ussd-string>1</ussd-string>"} {
		if got, err := read([]byte(in)); err == nil {
			t.Errorf("%s: %q", in, got)
		}
	}
}
