package family

import (
	"errors"
	"strings"
	"time"
)

// businessTZ is the business calendar timezone (UTC+8, no DST) used to turn
// date-only order start strings (YYYY-MM-DD) into Unix millisecond cutoffs.
var businessTZ = time.FixedZone("Asia/Shanghai", 8*3600)

func isValidOrderStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "refunded", "cancelled", "canceled", "void", "voided":
		return false
	default:
		return true
	}
}

func isGroupOwner(ownerEmail, memberEmail string) bool {
	owner := strings.ToLower(strings.TrimSpace(ownerEmail))
	member := strings.ToLower(strings.TrimSpace(memberEmail))
	return owner != "" && member == owner
}

func validateTermStartAt(startAt int64) error {
	if startAt < 0 {
		return errors.New("startAt must be >= 0 (Unix ms)")
	}
	if startAt > 0 && (startAt < 1e12 || startAt > 1e14) {
		return errors.New("startAt must be a Unix millisecond timestamp")
	}
	return nil
}

func parseOrderStartDateMS(start string) (int64, bool) {
	parsed, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(start), businessTZ)
	if err != nil {
		return 0, false
	}
	return parsed.UnixMilli(), true
}

func termStartMS(term Term) int64 {
	if term.StartAt > 0 {
		return term.StartAt
	}
	if ms, ok := parseOrderStartDateMS(term.Start); ok {
		return ms
	}
	return 0
}

func earliestValidOrderStart(terms []Term) (ms int64, exact bool) {
	for _, term := range terms {
		if !isValidOrderStatus(term.Status) {
			continue
		}
		curMS := termStartMS(term)
		if curMS > 0 && (ms == 0 || curMS < ms) {
			ms = curMS
			exact = term.StartAt > 0
		}
	}
	return ms, exact
}

func earliestValidOrderStartMS(terms []Term) int64 {
	ms, _ := earliestValidOrderStart(terms)
	return ms
}

// effectiveUsageSinceFor returns the authoritative anti-pollution cutoff
// timestamp (Unix ms) for a member:
//   - Family owner is exempt from order-start truncation (only explicit
//     usageSince > 0 applies).
//   - Non-owner members take max(explicitUsageSince, earliestValidOrderStartMS).
func effectiveUsageSinceFor(email, ownerEmail string, explicitUsageSince int64, terms []Term) int64 {
	if isGroupOwner(ownerEmail, email) {
		if explicitUsageSince > 0 {
			return explicitUsageSince
		}
		return 0
	}
	orderStartMS := earliestValidOrderStartMS(terms)
	if explicitUsageSince > orderStartMS {
		return explicitUsageSince
	}
	return orderStartMS
}

func customerEffectiveUsageSince(book directory, c Customer) int64 {
	owner := ""
	if c.Family != "" {
		owner = book.Owners[c.Family]
	}
	return effectiveUsageSinceFor(c.Email, owner, c.UsageSince, c.Terms)
}

func memberEffectiveUsageSince(current *group, person memberSpec) int64 {
	owner := ""
	if current != nil {
		owner = current.Owner
	}
	if isGroupOwner(owner, person.Name) {
		if person.UsageSince > 0 {
			return person.UsageSince
		}
		return 0
	}
	if person.UsageSince > person.OrderStartMS {
		return person.UsageSince
	}
	return person.OrderStartMS
}

// permitHistoryFromMS computes the effective HistoryFrom value (Unix ms, or 0
// meaning UsageFrom() == permit.From) for a newly redeemed permit.
//   - Owners keep full 7-day backfill unless explicit usageSince > 0 narrows it.
//   - Non-owners do not default to 7-day backfill on their first permit; only
//     existing members adding another device or holding an order predating
//     permit.From - 7d may backfill back to max(weekFloor, effSince) (and when
//     a date-only new order already has an earlier redeemed slot, clamped to at
//     least that slot's IssuedAt).
func permitHistoryFromMS(current *group, person memberSpec, slots []deviceAccess, slotIdx int) int64 {
	if slotIdx < 0 || slotIdx >= len(slots) {
		return 0
	}
	slot := slots[slotIdx]
	weekFloor := slot.Permit.From - weekMS
	effSince := memberEffectiveUsageSince(current, person)
	owner := ""
	if current != nil {
		owner = current.Owner
	}
	if isGroupOwner(owner, person.Name) {
		target := weekFloor
		if effSince > target {
			target = effSince
		}
		if target >= slot.Permit.From {
			return 0
		}
		return target
	}

	hasOtherDevice := false
	var earliestPriorIssued int64
	for i, other := range slots {
		if i == slotIdx || other.Revoked {
			continue
		}
		if (other.RedeemedAt > 0 || other.Upload != "") && other.IssuedAt > 0 && other.IssuedAt < slot.Permit.From {
			hasOtherDevice = true
			if earliestPriorIssued == 0 || other.IssuedAt < earliestPriorIssued {
				earliestPriorIssued = other.IssuedAt
			}
		}
	}
	hasOlderOrder := person.OrderStartMS > 0 && person.OrderStartMS < weekFloor
	if !hasOtherDevice && !hasOlderOrder {
		return 0
	}
	target := weekFloor
	if effSince > target {
		target = effSince
	}
	if person.UsageSince == 0 && !person.OrderStartExact && !hasOlderOrder && hasOtherDevice && earliestPriorIssued > target {
		target = earliestPriorIssued
	}
	if target >= slot.Permit.From {
		return 0
	}
	return target
}
