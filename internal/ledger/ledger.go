// Package ledger is the system of record for fund ownership. It owns every
// rule about who can hold what, and when.
package ledger

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxAmount caps a fund's total units and any price. It is 2^53-1, the
	// largest integer every JSON client can read exactly.
	MaxAmount = 1<<53 - 1

	// MaxBusinessDaysAhead is how far in the future a transfer may take effect.
	MaxBusinessDaysAhead = 5

	maxTextLength = 200
	dateLayout    = "2006-01-02"
	earliestDate  = Date("1900-01-01")
)

// Kind says why a request was refused.
type Kind int

const (
	Invalid  Kind = iota + 1 // the request can never succeed as written
	NotFound                 // the thing addressed does not exist
	Conflict                 // the request contradicts what is already recorded
)

// Error is a refusal the caller can act on. Any other error type returned by
// this package is an internal failure.
type Error struct {
	Kind    Kind
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func refuse(kind Kind, code, format string, args ...any) error {
	return &Error{Kind: kind, Code: code, Message: fmt.Sprintf(format, args...)}
}

// Date is a calendar date written YYYY-MM-DD. Valid dates sort as strings.
type Date string

func dateOf(t time.Time) Date { return Date(t.UTC().Format(dateLayout)) }

func (d Date) validate(field string) error {
	if d == "" {
		return refuse(Invalid, "invalid_date", "%s is required (YYYY-MM-DD)", field)
	}
	if _, err := time.Parse(dateLayout, string(d)); err != nil {
		return refuse(Invalid, "invalid_date", "%s must be a real date written YYYY-MM-DD", field)
	}
	if d < earliestDate {
		return refuse(Invalid, "invalid_date", "%s cannot be before %s", field, earliestDate)
	}
	return nil
}

// addBusinessDays counts Monday to Friday. Market holidays are not excluded.
func addBusinessDays(t time.Time, days int) time.Time {
	t = t.UTC()
	for days > 0 {
		t = t.AddDate(0, 0, 1)
		if wd := t.Weekday(); wd != time.Saturday && wd != time.Sunday {
			days--
		}
	}
	return t
}

type Owner struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type Fund struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	InceptionDate Date      `json:"inception_date"`
	TotalUnits    int64     `json:"total_units"`
	CreatedAt     time.Time `json:"created_at"`
}

// Allocation is an owner's stake when the fund is set up.
type Allocation struct {
	OwnerID string `json:"owner_id"`
	Units   int64  `json:"units"`
}

type NewFund struct {
	Name          string       `json:"name"`
	InceptionDate Date         `json:"inception_date"`
	Owners        []Allocation `json:"owners"`
}

type Holding struct {
	OwnerID string `json:"owner_id"`
	Name    string `json:"name"`
	Units   int64  `json:"units"`
	Percent string `json:"percent"` // rounded to 4 decimals; Units is authoritative
}

// Ownership is who owns a fund at the end of a given day.
type Ownership struct {
	FundID     string    `json:"fund_id"`
	AsOf       Date      `json:"as_of"`
	TotalUnits int64     `json:"total_units"`
	Owners     []Holding `json:"owners"`
}

type NewTransfer struct {
	FromOwnerID   string `json:"from_owner_id"`
	ToOwnerID     string `json:"to_owner_id"`
	Units         int64  `json:"units"`
	PriceUSDCents *int64 `json:"price_usd_cents"` // total paid; informational
	EffectiveDate Date   `json:"effective_date"`
}

type EntryType string

const (
	TypeAllocation EntryType = "allocation"
	TypeTransfer   EntryType = "transfer"
	TypeReversal   EntryType = "reversal"
)

// Entry is one immutable line in a fund's ledger.
type Entry struct {
	ID            string    `json:"id"`
	Type          EntryType `json:"type"`
	FundID        string    `json:"fund_id"`
	FromOwnerID   *string   `json:"from_owner_id"` // null for allocations
	ToOwnerID     string    `json:"to_owner_id"`
	Units         int64     `json:"units"`
	PriceUSDCents *int64    `json:"price_usd_cents"`
	EffectiveDate Date      `json:"effective_date"`
	RecordedAt    time.Time `json:"recorded_at"`
	ReversesID    *string   `json:"reverses_id"`
}

// matches reports whether e is what recording t would have produced.
func (e Entry) matches(t NewTransfer) bool {
	samePrice := e.PriceUSDCents == nil && t.PriceUSDCents == nil ||
		e.PriceUSDCents != nil && t.PriceUSDCents != nil && *e.PriceUSDCents == *t.PriceUSDCents
	return e.FromOwnerID != nil && *e.FromOwnerID == t.FromOwnerID &&
		e.ToOwnerID == t.ToOwnerID && e.Units == t.Units &&
		e.EffectiveDate == t.EffectiveDate && samePrice
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// cleanID returns the canonical (lowercase) form of an id.
func cleanID(field, id string) (string, error) {
	id = strings.ToLower(id)
	if !uuidPattern.MatchString(id) {
		return "", refuse(Invalid, "invalid_id", "%s must be a UUID", field)
	}
	return id, nil
}

func cleanText(field, s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", refuse(Invalid, "invalid_text", "%s is required", field)
	}
	if utf8.RuneCountInString(s) > maxTextLength {
		return "", refuse(Invalid, "invalid_text", "%s cannot be longer than %d characters", field, maxTextLength)
	}
	if !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) {
		return "", refuse(Invalid, "invalid_text", "%s contains invalid characters", field)
	}
	return s, nil
}

func validateUnits(field string, units int64) error {
	if units < 1 || units > MaxAmount {
		return refuse(Invalid, "invalid_units", "%s must be a whole number from 1 to %d", field, int64(MaxAmount))
	}
	return nil
}

// clean validates everything that can be checked without the database and
// returns a normalized copy.
func (f NewFund) clean(today Date) (NewFund, error) {
	var err error
	if f.Name, err = cleanText("name", f.Name); err != nil {
		return f, err
	}
	if err := f.InceptionDate.validate("inception_date"); err != nil {
		return f, err
	}
	if f.InceptionDate > today {
		return f, refuse(Invalid, "invalid_date", "inception_date cannot be after today (%s UTC)", today)
	}
	if len(f.Owners) == 0 {
		return f, refuse(Invalid, "owners_required", "a fund needs at least one owner")
	}

	owners := make([]Allocation, len(f.Owners))
	seen := make(map[string]bool, len(f.Owners))
	var total int64
	for i, a := range f.Owners {
		if a.OwnerID, err = cleanID(fmt.Sprintf("owners[%d].owner_id", i), a.OwnerID); err != nil {
			return f, err
		}
		if err := validateUnits(fmt.Sprintf("owners[%d].units", i), a.Units); err != nil {
			return f, err
		}
		if seen[a.OwnerID] {
			return f, refuse(Invalid, "duplicate_owner", "owner %s is listed more than once", a.OwnerID)
		}
		seen[a.OwnerID] = true
		// Cannot overflow: both sides are at most 2^53-1.
		if total += a.Units; total > MaxAmount {
			return f, refuse(Invalid, "invalid_units", "the fund's total units cannot exceed %d", int64(MaxAmount))
		}
		owners[i] = a
	}
	f.Owners = owners
	return f, nil
}

func (t NewTransfer) clean() (NewTransfer, error) {
	var err error
	if t.FromOwnerID, err = cleanID("from_owner_id", t.FromOwnerID); err != nil {
		return t, err
	}
	if t.ToOwnerID, err = cleanID("to_owner_id", t.ToOwnerID); err != nil {
		return t, err
	}
	if t.FromOwnerID == t.ToOwnerID {
		return t, refuse(Invalid, "same_owner", "from_owner_id and to_owner_id must differ")
	}
	if err := validateUnits("units", t.Units); err != nil {
		return t, err
	}
	if p := t.PriceUSDCents; p != nil && (*p < 0 || *p > MaxAmount) {
		return t, refuse(Invalid, "invalid_price", "price_usd_cents must be a whole number from 0 to %d", int64(MaxAmount))
	}
	return t, t.EffectiveDate.validate("effective_date")
}
