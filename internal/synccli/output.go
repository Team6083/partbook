package synccli

// What goes to the terminal. Most of it comes from the files of a pull
// request or from the server, so it is kept on its line, and secrets are
// removed.

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// redactor removes secrets from everything written through it.
type redactor struct{ secrets []string }

func (r *redactor) hide(secrets ...string) {
	for _, s := range secrets {
		// Too short to be a real secret, and replacing it would garble the output.
		if len(s) >= 4 {
			r.secrets = append(r.secrets, s)
		}
	}
}

func (r *redactor) redact(s string) string {
	for _, secret := range r.secrets {
		s = strings.ReplaceAll(s, secret, "[redacted]")
	}
	return s
}

type redactWriter struct {
	w io.Writer
	r *redactor
}

func (w redactWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(w.w, w.r.redact(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

func printf(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

// clean makes s safe to print on one line: control and invisible formatting
// characters, line breaks included, are shown escaped.
func clean(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch {
		case unicode.IsGraphic(c):
			b.WriteRune(c)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\t':
			b.WriteString(`\t`)
		default:
			fmt.Fprintf(&b, `\u%04x`, c)
		}
	}
	return b.String()
}

// show is a value of a change as JSON, which tells "" from null.
func show(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return clean(fmt.Sprint(v))
	}
	return clean(strings.TrimSuffix(b.String(), "\n"))
}
