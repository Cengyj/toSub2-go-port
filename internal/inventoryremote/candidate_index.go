package inventoryremote

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type candidateOwner struct{ user, account string }

// Extra evidence on a live restricted listing can only prevent a create.
// Display-only names, saved settings and CPA quota keys cannot opt into it.
func (r *Record) candidateKeys(target string) (email, member string) {
	if target != "sub2api" {
		return r.Email, ""
	}
	email = r.Email
	if email == "" && r.sub2ExplicitMail && r.Account != nil {
		email = r.Account.Email
	}
	return email, first(r.QuotaID, r.sub2CandidateID)
}

// CandidateIndex applies CandidateConflict to an ordered batch. Positions are
// one-based so a missing key is distinct from the first remote record. It lives
// for one plan only. An adapter still checks its own fresh listing before send.
type CandidateIndex struct {
	cpa      bool
	count    int
	byEmail  map[string]int
	byOwner  map[candidateOwner]int
	byMember map[string]int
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
		email, member := r.candidateKeys(target)
		x.remember(foldCandidateEmail(email), candidateOwner{r.UserID, r.AccountID})
		if member != "" && x.byMember[member] == 0 {
			if x.byMember == nil {
				x.byMember = make(map[string]int)
			}
			x.byMember[member] = x.count
		}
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
	key := foldCandidateEmail(email)
	owner := candidateOwner{user, account}
	if reason := x.conflict(key, owner); reason != "" {
		return reason
	}
	x.remember(key, owner)
	return ""
}

// Reserve excludes an identity from this plan without admitting a new
// candidate. A row with only a member key never reserves a mailbox.
func (x *CandidateIndex) Reserve(email, user, workspace string) {
	x.remember(foldCandidateEmail(email), candidateOwner{user, workspace})
}

// HasEmail checks only the known part of a login candidate. A negative
// answer cannot authorize sending the resulting grant.
func (x *CandidateIndex) HasEmail(email string) bool {
	return x != nil && x.byEmail[foldCandidateEmail(email)] != 0
}

// Conflict performs the same lookup without admitting a candidate. An
// unsent login or a blocked probe is not evidence of a saved upload.
func (x *CandidateIndex) Conflict(email, user, workspace string) string {
	return x.conflict(foldCandidateEmail(email), candidateOwner{user, workspace})
}

func (x *CandidateIndex) conflict(email string, owner candidateOwner) string {
	user, account := owner.user, owner.account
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
	if x.byMember != nil {
		consider(x.byMember[quotaID(user, account)])
	}
	if x.cpa {
		consider(x.byOwner[candidateOwner{"", account}])
		consider(x.byOwner[candidateOwner{}])
	}
	if first > x.count {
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
