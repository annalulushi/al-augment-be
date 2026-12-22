package ledger

import (
	"testing"
	"time"
)

func TestAddBusinessDays(t *testing.T) {
	tests := []struct{ name, from, want string }{
		{"Monday lands on next Monday", "2026-03-02", "2026-03-09"},
		{"Wednesday skips one weekend", "2026-03-04", "2026-03-11"},
		{"Friday skips one weekend", "2026-03-06", "2026-03-13"},
		{"Saturday counts from Monday", "2026-03-07", "2026-03-13"},
		{"Sunday counts from Monday", "2026-03-08", "2026-03-13"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			from, err := time.Parse(dateLayout, tt.from)
			if err != nil {
				t.Fatal(err)
			}
			if got := dateOf(addBusinessDays(from, 5)); got != Date(tt.want) {
				t.Errorf("5 business days after %s = %s, want %s", tt.from, got, tt.want)
			}
		})
	}
}

func TestDateValidate(t *testing.T) {
	for _, d := range []Date{"2026-02-28", "2024-02-29", "1900-01-01"} {
		if err := d.validate("date"); err != nil {
			t.Errorf("%q: unexpected error %v", d, err)
		}
	}
	for _, d := range []Date{"", "2026-02-29", "2026-2-1", "02/01/2026", "2026-01-01T00:00:00Z", "0000-01-01"} {
		if err := d.validate("date"); err == nil {
			t.Errorf("%q: accepted, want an error", d)
		}
	}
}
