package inventoryremote

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type candidateOwner struct{ user, account string }

// CandidateIndex applies CandidateConflict to an ordered batch. Positions are
// one-based so a missing key is distinct from the first remote record. It lives
// for one plan only. An adapter still checks its own fresh listing before send.
type CandidateIndex struct {
	cpa     bool
	count   int
	byEmail map[string]int
	byOwner map[candidateOwner]int
}

// NewCandidateIndex includes out-of-scope records. Limited Sub2API responses
// usually contain no grant identities, so avoid reserving room for their
// display metadata. Any explicit identities are still indexed.
func NewCandidateIndex(target string, records []Record, candidates int) *CandidateIndex {
	size := candidates
	if target == "cpa" {
		size += len(records)
	}
	x := &CandidateIndex{cpa: target == "cpa", byEmail: make(map[string]int, size), byOwner: make(map[candidateOwner]int, size)}
	for i := range records {
		r := &records[i]
		x.remember(foldCandidateEmail(r.Email), candidateOwner{r.UserID, r.AccountID})
	}
	return x
}

func (x *CandidateIndex) remember(email string, owner candidateOwner) {
	x.count++
	if email != "" && x.byEmail[email] == 0 {
		x.byEmail[email] = x.count
	}
	// The empty user key is reserved for completely anonymous CPA rows.
	if (owner.user != "" || x.cpa && email == "") && x.byOwner[owner] == 0 {
		x.byOwner[owner] = x.count
	}
}

// CheckAndAdd returns the first conflicting row's reason. Only an accepted
// candidate participates in the checks for subsequent local queue entries.
func (x *CandidateIndex) CheckAndAdd(email, user, account string) string {
	email = foldCandidateEmail(email)
	owner := candidateOwner{user, account}
	mailHit, ownerHit := x.byEmail[email], x.byOwner[owner]
	first := x.count + 1
	consider := func(pos int) {
		if pos != 0 && pos < first {
			first = pos
		}
	}
	consider(mailHit)
	consider(ownerHit)
	consider(x.byOwner[candidateOwner{user, ""}]) // user's workspace is missing
	if x.cpa {
		consider(x.byOwner[candidateOwner{"", account}])
		consider(x.byOwner[candidateOwner{}])
	}
	if first > x.count {
		x.remember(email, owner)
		return ""
	}
	// A complete match must be the first hit on both keys. An earlier
	// ambiguous row keeps precedence even when an exact match follows.
	if mailHit == first && ownerHit == first && user != "" && account != "" {
		return "remote_exists"
	}
	return "identity_conflict"
}

// Use the same Unicode simple-fold classes as strings.EqualFold. Keep ASCII
// keys lowercase so the common, already normalized email needs no allocation.
func foldCandidateEmail(s string) string {
	return strings.Map(func(r rune) rune {
		for r >= utf8.RuneSelf {
			next := unicode.SimpleFold(r)
			if next <= r {
				r = next
				break
			}
			r = next
		}
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}
