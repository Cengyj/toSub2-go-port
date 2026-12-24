package inventoryremote

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func TestCandidateIndexFirstConflict(t *testing.T) {
	exact := Record{Email: "S@example.invalid", UserID: "u", AccountID: "team"}
	other := Record{Email: "ſ@example.invalid", UserID: "other", AccountID: "team"}
	wild := Record{UserID: "u"}
	for _, tc := range []struct {
		name, target string
		records      []Record
		want         string
	}{
		{"exact outside scope", "cpa", []Record{exact, other}, "remote_exists"},
		{"earlier email", "sub2api", []Record{other, exact}, "identity_conflict"},
		{"earlier unscoped user", "sub2api", []Record{wild, exact}, "identity_conflict"},
		{"exact before unscoped user", "sub2api", []Record{exact, wild}, "remote_exists"},
		{"same owner different email", "cpa", []Record{{Email: "other@example.invalid", UserID: "u", AccountID: "team"}, exact}, "identity_conflict"},
		{"anonymous global", "cpa", []Record{{}, exact}, "identity_conflict"},
		{"anonymous workspace", "cpa", []Record{{AccountID: "team"}, exact}, "identity_conflict"},
		{"anonymous another workspace", "cpa", []Record{{AccountID: "elsewhere"}, exact}, "remote_exists"},
		{"anonymous after exact", "cpa", []Record{exact, {}}, "remote_exists"},
		{"no match from display", "sub2api", []Record{{Account: &AccountSettings{Name: exact.Email, Email: exact.Email}}}, ""},
		{"same Sub2 member", "sub2api", []Record{{QuotaID: quotaID("u", "team")}}, "identity_conflict"},
		{"same Sub2 member first", "sub2api", []Record{{QuotaID: quotaID("u", "team")}, exact}, "identity_conflict"},
		{"same Sub2 member last", "sub2api", []Record{exact, {QuotaID: quotaID("u", "team")}}, "remote_exists"},
		{"another member", "sub2api", []Record{{QuotaID: quotaID("other", "team")}}, ""},
		{"another team", "sub2api", []Record{{QuotaID: quotaID("u", "elsewhere")}}, ""},
		{"CPA file evidence is independent", "cpa", []Record{{QuotaID: quotaID("u", "team"), Email: "another@example.invalid"}}, ""},
		{"different workspace", "cpa", []Record{{UserID: "u", AccountID: "other"}}, ""},
		{"email with no user", "cpa", []Record{{Email: "other@example.invalid", AccountID: "team"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CandidateConflict(tc.target, "s@example.invalid", "u", "team", tc.records); got != tc.want {
				t.Errorf("adapter got %q, want %q", got, tc.want)
			}
			x := NewCandidateIndex(tc.target, tc.records, 1)
			if got := x.CheckAndAdd("s@example.invalid", "u", "team"); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCandidateEmailKeyMatchesEqualFold(t *testing.T) {
	// Lowercasing merges dotted I incorrectly and misses long s. The other
	// cases include a three-element class, a titlecase letter and bad UTF-8.
	samples := []string{"", "I", "i", "İ", "ı", "S", "ſ", "s", "K", "K", "k", "Σ", "ς", "σ", "Ǆ", "ǅ", "ǆ", "ß", "SS", "ẞ", "\xff", "\xfe", "�"}
	for _, a := range samples {
		for _, b := range samples {
			if (foldCandidateEmail(a) == foldCandidateEmail(b)) != strings.EqualFold(a, b) {
				t.Fatalf("email folding differs for %q, %q", a, b)
			}
		}
	}
}

func TestCandidateIndexMatchesOrderedScan(t *testing.T) {
	rng := rand.New(rand.NewPCG(44, 20261219))
	pick := func(values []string) string { return values[rng.IntN(len(values))] }
	emails := []string{"", "a", "A", "b", "C", "d", "S", "ſ", "k", "K", "İ", "i", "a/b", "b\x00c"}
	ids := []string{"", "a", "A", "a/b", "b/c", "a\x00b", "b\x00c", "b", "c", "d"}
	randomRow := func() Record {
		return Record{Email: pick(emails), UserID: pick(ids), AccountID: pick(ids), InScope: rng.IntN(2) == 0}
	}
	for _, target := range []string{"cpa", "sub2api"} {
		for trial := range 300 {
			rows := make([]Record, rng.IntN(25))
			for i := range rows {
				rows[i] = randomRow()
			}
			x := NewCandidateIndex(target, rows, 64)
			for i := range 64 {
				r := randomRow()
				if len(rows) != 0 && rng.IntN(5) == 0 {
					r = rows[rng.IntN(len(rows))]
				}
				want := CandidateConflict(target, r.Email, r.UserID, r.AccountID, rows)
				if got := x.CheckAndAdd(r.Email, r.UserID, r.AccountID); got != want {
					t.Fatalf("%s trial %d, candidate %d: got %q, expected %q", target, trial, i, got, want)
				}
				if want == "" {
					rows = append(rows, r)
				}
			}
		}
	}
}
