package family

import (
	"cmp"
	"slices"
	"time"
)

const freshMS = int64(45 * time.Minute / time.Millisecond)

type sample struct {
	At int64
	Window
}

type period struct {
	Reset     int64
	Entries   map[string]sample
	FirstRead int64
	Read      int64
	Used      float64
	Conflict  bool
	Recovered bool
}

type archive struct {
	Start, End int64
	Entries    map[string]sample
	Uncertain  bool
}

type ledger struct {
	Current period
	Pending *period
	History []archive
}

func newPeriod(reset int64) period {
	return period{Reset: reset, Entries: map[string]sample{}}
}

func (window *Window) retain(before Window) {
	if window.USD()+1e-7 < before.USD() {
		overlap := window.Overlap
		window.Amount = before.Amount
		window.Overlap = window.Overlap || overlap
		window.Last, window.AtRead, window.Codes = before.Last, before.AtRead, before.Codes
		if window.Last <= window.Read {
			window.AtRead = window.USD()
		}
		window.Retained = true
	}
	window.Retained = window.Retained || before.Retained
	window.Incomplete = window.Incomplete || window.Retained
}

func (cycle *period) put(member string, at int64, window Window) {
	before := cycle.Entries[member]
	if at <= before.At || window.Read < before.Read {
		return
	}
	window.retain(before.Window)
	cycle.Entries[member] = sample{at, window}
	cycle.Recovered = cycle.Recovered || window.Recovered
	if cycle.FirstRead == 0 {
		cycle.FirstRead = window.Read
	}
	switch {
	case window.Read < cycle.Read:
		if *window.Used > cycle.Used && !window.Conflict {
			cycle.Recovered = true
		}
	case window.Read == cycle.Read:
		cycle.Conflict = cycle.Conflict || window.Conflict || cycle.Used != *window.Used
	case window.Conflict:
		cycle.Conflict = true
	default:
		cycle.Recovered = cycle.Recovered || *window.Used < cycle.Used
		cycle.Used = *window.Used
		cycle.Read = window.Read
		cycle.Conflict = false
	}
}

func (book *ledger) advance(next period) {
	cycle := book.Current
	end := min(cycle.Reset, next.Reset-weekMS)
	past := archive{Start: cycle.Reset - weekMS, End: end, Entries: map[string]sample{}}
	for member, entry := range cycle.Entries {
		past.record(member, entry)
	}
	for member, entry := range next.Entries {
		for _, closed := range entry.Previous {
			if past.Start == closed.Start && past.End == closed.End {
				past.record(member, sample{At: entry.At, Window: Window{Amount: closed.Amount}})
			}
		}
	}
	book.History = append([]archive{past}, book.History...)
	book.History = book.History[:min(len(book.History), historyLimit)]
	book.Current = next
	book.Pending = nil
}

func (past *archive) record(member string, entry sample) {
	before := past.Entries[member]
	if entry.At <= before.At || entry.Last >= past.End {
		return
	}
	entry.retain(before.Window)
	amount := entry.Amount
	amount.Incomplete = amount.Incomplete || entry.At < past.End
	past.Entries[member] = sample{At: entry.At, Window: Window{Amount: amount}}
}

func (book *ledger) accept(member string, at int64, window Window) {
	cycle := &book.Current
	start := window.Reset - weekMS
	if at <= cycle.Entries[member].At && window.Reset >= cycle.Reset {
		return
	}
	switch {
	case window.Reset < cycle.Reset:
		if window.Read > cycle.Read && window.Read >= cycle.Reset-weekMS {
			cycle.Conflict = true
		}
		for index := range book.History {
			past := &book.History[index]
			if past.Start == start && window.Read < past.End && at < past.End {
				past.record(member, sample{at, window})
			}
		}
		return
	case window.Reset == cycle.Reset:
		if pending := book.Pending; pending != nil && window.Read >= pending.Reset-weekMS {
			if window.Read <= pending.Read || window.Conflict {
				return
			}
			book.Pending = nil
		}
		cycle.put(member, at, window)
	case window.Conflict || window.Read <= cycle.Read:
		return
	case start >= cycle.Reset:
		next := newPeriod(window.Reset)
		next.put(member, at, window)
		book.advance(next)
	case start <= cycle.Read || window.Reset-cycle.Reset <= int64(5*time.Minute/time.Millisecond):
		cycle.Conflict = true
		return
	default:
		pending := book.Pending
		if pending == nil || pending.Reset != window.Reset {
			if pending != nil && pending.Read >= window.Read {
				return
			}
			next := newPeriod(window.Reset)
			book.Pending = &next
			pending = &next
		}
		pending.put(member, at, window)
		if pending.Conflict || pending.Recovered || pending.Used >= cycle.Used {
			return
		}
		if len(pending.Entries) > 1 || pending.Read-pending.FirstRead >= int64(5*time.Minute/time.Millisecond) {
			book.advance(*pending)
		}
	}
	for _, closed := range window.Previous {
		for index := range book.History {
			past := &book.History[index]
			if past.Start == closed.Start && past.End == closed.End {
				past.record(member, sample{At: at, Window: Window{Amount: closed.Amount}})
			}
		}
	}
}

func (past archive) summary(group *group) Closed {
	closed := Closed{Start: past.Start, End: past.End}
	for _, member := range group.Members {
		entry, found := past.Entries[digest(member.Name)]
		if !found || past.Uncertain {
			closed.Incomplete = true
			continue
		}
		closed.add(entry.Amount)
	}
	return closed
}

func (book *ledger) report(name string, group *group, now int64) Pool {
	cycle := book.Current
	pool := Pool{Name: name, Start: cycle.Reset - weekMS, Reset: cycle.Reset, Read: cycle.Read, History: []Closed{}, Members: []Member{}}
	if now >= cycle.Reset {
		past := archive{Start: pool.Start, End: cycle.Reset, Entries: cycle.Entries, Uncertain: book.Pending != nil}
		closed := past.summary(group)
		closed.Incomplete = true
		pool.History = append(pool.History, closed)
		pool.Start, pool.Reset, pool.Read = 0, 0, 0
		pool.Reason = "expired"
	}
	for _, past := range book.History {
		if len(pool.History) == historyLimit {
			break
		}
		pool.History = append(pool.History, past.summary(group))
	}
	if pool.Reason != "" {
		return pool
	}
	if book.Pending != nil {
		pool.Start = 0
		pool.Reason = "boundary"
		pool.Total.Incomplete = true
		return pool
	}
	var entries []sample
	for _, person := range group.Members {
		entry, found := cycle.Entries[digest(person.Name)]
		member := Member{Name: person.Name, At: entry.At, Codes: entry.Codes, Amount: entry.Amount}
		if !found || entry.At > now || now-entry.At > freshMS {
			member.Incomplete = true
		}
		pool.Total.add(member.Amount)
		pool.Members = append(pool.Members, member)
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(left, right sample) int { return cmp.Compare(right.Read, left.Read) })
	for _, entry := range entries {
		if entry.Conflict {
			cycle.Conflict = true
		}
	}
	switch {
	case cycle.Conflict:
		pool.Reason = "conflict"
	case cycle.Read > now || now-cycle.Read > freshMS:
		pool.Reason = "stale"
	default:
		pool.Used = &cycle.Used
		switch {
		case cycle.Recovered:
			pool.Reason = "recovered"
		case pool.Total.Unpriced > 0:
			pool.Reason = "unpriced"
		case pool.Total.Incomplete:
			pool.Reason = "coverage"
		case cycle.Used < 5 || pool.Total.USD() == 0:
			pool.Reason = "low"
		default:
			pool.estimate(entries, now)
		}
	}
	return pool
}

func (pool *Pool) estimate(entries []sample, now int64) {
	for _, candidate := range entries {
		if candidate.Read > now || now-candidate.Read > freshMS || *candidate.Used < 5 {
			continue
		}
		var amount float64
		aligned := true
		for _, entry := range entries {
			switch {
			case entry.Read == candidate.Read:
				if *entry.Used != *candidate.Used {
					aligned = false
				}
				amount += entry.AtRead
			case entry.Last <= candidate.Read && entry.At >= candidate.Read:
				amount += entry.USD()
			default:
				aligned = false
			}
		}
		if aligned && amount > 0 {
			pool.Read, pool.Used = candidate.Read, candidate.Used
			pool.AtRead, pool.Estimate = amount, amount*100 / *candidate.Used
			return
		}
	}
	pool.Reason = "cutoff"
}
