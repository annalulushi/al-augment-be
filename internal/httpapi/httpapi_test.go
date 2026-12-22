package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/annalulushi/al-augment-be/internal/ledger"
	"github.com/annalulushi/al-augment-be/internal/testdb"
)

type client struct {
	t    *testing.T
	h    http.Handler
	pool *pgxpool.Pool
}

func newClient(t *testing.T) client {
	t.Parallel() // safe: every test has its own schema
	pool := testdb.New(t)
	clock := func() time.Time { return time.Date(2026, 3, 4, 15, 0, 0, 0, time.UTC) }
	return client{t, New(ledger.NewStore(pool, clock)), pool}
}

// do sends a request, checks the status and returns the decoded JSON body.
func (c client) do(method, path, key, body string, wantStatus int) map[string]any {
	c.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		c.t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, wantStatus, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		c.t.Errorf("%s %s Content-Type = %q", method, path, ct)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		c.t.Fatalf("%s %s returned invalid JSON: %v", method, path, err)
	}
	return out
}

func (c client) wantError(method, path, key, body string, status int, code string) {
	c.t.Helper()
	out := c.do(method, path, key, body, status)
	detail, _ := out["error"].(map[string]any)
	if detail["code"] != code || detail["message"] == "" {
		c.t.Errorf("%s %s error = %v, want code %q and a message", method, path, out, code)
	}
}

func (c client) owner(name string) string {
	c.t.Helper()
	return c.do("POST", "/owners", "", fmt.Sprintf(`{"name":%q}`, name), 201)["id"].(string)
}

// holdings maps owner name to percent.
func (c client) holdings(path string) map[string]string {
	c.t.Helper()
	got := map[string]string{}
	for _, o := range c.do("GET", path, "", "", 200)["owners"].([]any) {
		h := o.(map[string]any)
		got[h["name"].(string)] = h["percent"].(string)
	}
	return got
}

func TestFullStory(t *testing.T) {
	c := newClient(t)
	if owners := c.do("GET", "/owners", "", "", 200)["owners"]; owners == nil {
		t.Error("an empty list should be [], not null")
	}
	ann, bob := c.owner("Ann"), c.owner("Bob")
	if n := len(c.do("GET", "/owners", "", "", 200)["owners"].([]any)); n != 2 {
		t.Errorf("%d owners listed, want 2", n)
	}

	fund := c.do("POST", "/funds", "", fmt.Sprintf(
		`{"name":"Fund I","inception_date":"2026-01-01","owners":[{"owner_id":%q,"units":1000}]}`, ann), 201)
	base := "/funds/" + fund["id"].(string)
	if got := c.do("GET", base, "", "", 200); got["name"] != "Fund I" || got["total_units"] != 1000.0 {
		t.Errorf("fund = %v", got)
	}
	if n := len(c.do("GET", "/funds", "", "", 200)["funds"].([]any)); n != 1 {
		t.Errorf("%d funds listed, want 1", n)
	}

	body := fmt.Sprintf(`{"from_owner_id":%q,"to_owner_id":%q,"units":250,"price_usd_cents":1250050,"effective_date":"2026-02-01"}`, ann, bob)
	sale := c.do("POST", base+"/transfers", "k1", body, 201)
	if sale["type"] != "transfer" || sale["price_usd_cents"] != 1250050.0 {
		t.Errorf("transfer = %v", sale)
	}
	if retry := c.do("POST", base+"/transfers", "k1", body, 200); retry["id"] != sale["id"] {
		t.Errorf("retry returned %v, want the original %v", retry["id"], sale["id"])
	}

	if got := c.holdings(base + "/owners"); got["Ann"] != "75.0000" || got["Bob"] != "25.0000" {
		t.Errorf("owners today = %v", got)
	}
	if got := c.holdings(base + "/owners?as_of=2026-01-31"); len(got) != 1 || got["Ann"] != "100.0000" {
		t.Errorf("owners before the sale = %v", got)
	}

	reversal := base + "/transfers/" + sale["id"].(string) + "/reversal"
	if got := c.do("POST", reversal, "", "", 201); got["type"] != "reversal" || got["reverses_id"] != sale["id"] {
		t.Errorf("reversal = %v", got)
	}
	c.wantError("POST", reversal, "", "", 409, "already_reversed")
	if n := len(c.do("GET", base+"/transfers", "", "", 200)["transfers"].([]any)); n != 3 {
		t.Errorf("ledger has %d entries, want 3", n)
	}
}

func TestErrors(t *testing.T) {
	c := newClient(t)
	ann, bob := c.owner("Ann"), c.owner("Bob")
	fund := c.do("POST", "/funds", "", fmt.Sprintf(
		`{"name":"Fund I","inception_date":"2026-01-01","owners":[{"owner_id":%q,"units":10}]}`, ann), 201)
	base := "/funds/" + fund["id"].(string)
	const missing = "/funds/00000000-0000-0000-0000-000000000000"
	transfer := func(units string) string {
		return fmt.Sprintf(`{"from_owner_id":%q,"to_owner_id":%q,"units":%s,"effective_date":"2026-02-01"}`, ann, bob, units)
	}

	c.wantError("POST", "/owners", "", `{"name":`, 400, "malformed_request")
	c.wantError("POST", "/owners", "", ``, 400, "malformed_request")
	c.wantError("POST", "/owners", "", `{"name":"A"}{"name":"B"}`, 400, "malformed_request")
	c.wantError("POST", "/owners", "", `{"nmae":"typo"}`, 400, "malformed_request")
	c.wantError("POST", "/owners", "", `{"name":"`+strings.Repeat("x", maxBodyBytes)+`"}`, 400, "malformed_request")
	c.wantError("POST", "/owners", "", `{"name":""}`, 422, "invalid_text")
	c.wantError("POST", "/funds", "", `{"name":"New","inception_date":"2026-01-01","owners":[]}`, 422, "owners_required")
	c.wantError("GET", missing, "", "", 404, "fund_not_found")
	c.wantError("GET", missing+"/owners", "", "", 404, "fund_not_found")
	c.wantError("GET", missing+"/transfers", "", "", 404, "fund_not_found")
	c.wantError("GET", "/funds/not-a-uuid", "", "", 422, "invalid_id")
	c.wantError("GET", base+"/owners?as_of=2020-01-01", "", "", 422, "date_out_of_range")
	c.wantError("POST", base+"/transfers", "", transfer("1"), 422, "invalid_text") // no key
	c.wantError("POST", base+"/transfers", "k", transfer("1.5"), 400, "malformed_request")
	c.wantError("POST", base+"/transfers", "k", strings.Replace(transfer("1"), `"units"`, `"price_usd_cents":10.5,"units"`, 1), 400, "malformed_request")
	c.wantError("POST", base+"/transfers", "k", transfer("11"), 409, "insufficient_units")
	c.do("POST", base+"/transfers", "k", transfer("1"), 201) // refusals did not use up the key
	c.wantError("POST", base+"/transfers", "k", transfer("2"), 409, "idempotency_key_reused")
	c.wantError("POST", base+"/transfers/00000000-0000-0000-0000-000000000000/reversal", "", "", 404, "transfer_not_found")
	c.wantError("DELETE", base, "", "", 404, "no_such_endpoint")
}

func TestInternalErrorsAreNotLeaked(t *testing.T) {
	c := newClient(t)
	if _, err := c.pool.Exec(t.Context(), `alter table owners rename to hidden`); err != nil {
		t.Fatal(err)
	}
	out := c.do("GET", "/owners", "", "", 500)
	if s := fmt.Sprint(out); !strings.Contains(s, "internal_error") || strings.Contains(s, "relation") {
		t.Errorf("response = %s, want a generic internal_error", s)
	}
}
