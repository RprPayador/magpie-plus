package family

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

type memberPool struct {
	Name               string             `json:"name"`
	Start              int64              `json:"start,omitempty"`
	CycleStart         int64              `json:"cycleStart,omitempty"`
	Used               *float64           `json:"used,omitempty"`
	SessionUsed        *float64           `json:"sessionUsed,omitempty"`
	SessionReset       int64              `json:"sessionReset,omitempty"`
	Read               int64              `json:"read"`
	Reset              int64              `json:"reset"`
	CapacityX          float64            `json:"capacityX,omitempty"`
	Estimate           float64            `json:"estimate,omitempty"`
	EstimateBasis      string             `json:"estimateBasis,omitempty"`
	EstimateBias       string             `json:"estimateBias,omitempty"`
	EstimateNote       string             `json:"estimateNote,omitempty"`
	EarlyResetCount    int                `json:"earlyResetCount,omitempty"`
	EarlyResetAt       int64              `json:"earlyResetAt,omitempty"`
	EarlyResets        []int64            `json:"earlyResets,omitempty"`
	AtRead             float64            `json:"atRead,omitempty"`
	QuotaSource        string             `json:"quotaSource,omitempty"`
	QuotaReadAt        int64              `json:"quotaReadAt,omitempty"`
	LastUsageAt        int64              `json:"lastUsageAt,omitempty"`
	QuotaBehindUsage   bool               `json:"quotaBehindUsage,omitempty"`
	QuotaLagSeconds    int64              `json:"quotaLagSeconds,omitempty"`
	Observations       []QuotaObservation `json:"observations,omitempty"`
	CycleObservations  []QuotaObservation `json:"cycleObservations,omitempty"`
	UsageTimeline      []MemberPoint      `json:"usageTimeline,omitempty"`
	CycleUsageTimeline []MemberPoint      `json:"cycleUsageTimeline,omitempty"`
	Audit              *QuotaAudit        `json:"audit,omitempty"`
}

type memberUsage struct {
	Pool                    string        `json:"pool"`
	At                      int64         `json:"at"`
	TotalTokens             int64         `json:"totalTokens,omitempty"`
	EstimatedTokens         bool          `json:"estimatedTokens,omitempty"`
	WindowPct               *float64      `json:"windowPct,omitempty"`
	WindowPctBasis          string        `json:"windowPctBasis,omitempty"`
	SharePct                *float64      `json:"sharePct,omitempty"`
	TimelineSource          string        `json:"timelineSource,omitempty"`
	Timeline                []MemberPoint `json:"timeline,omitempty"`
	QuotaLimitX             float64       `json:"quotaLimitX,omitempty"`
	QuotaLimitPct           float64       `json:"quotaLimitPct,omitempty"`
	QuotaLimitUsedPct       *float64      `json:"quotaLimitUsedPct,omitempty"`
	OverQuotaLimit          bool          `json:"overQuotaLimit,omitempty"`
	DeviceCount             int           `json:"deviceCount,omitempty"`
	PreReset                *Amount       `json:"preReset,omitempty"`
	PreResetTokens          int64         `json:"preResetTokens,omitempty"`
	PreResetEstimatedTokens bool          `json:"preResetEstimatedTokens,omitempty"`
	CycleTimeline           []MemberPoint `json:"cycleTimeline,omitempty"`
	Amount
}

type memberRow struct {
	Name          string        `json:"name"`
	You           bool          `json:"you,omitempty"`
	ViewOnly      bool          `json:"viewOnly,omitempty"`
	QuotaLimitX   float64       `json:"quotaLimitX,omitempty"`
	QuotaLimitPct float64       `json:"quotaLimitPct,omitempty"`
	DeviceCount   int           `json:"deviceCount,omitempty"`
	Online        *bool         `json:"online,omitempty"`
	LastSeen      int64         `json:"lastSeen,omitempty"`
	ClientState   string        `json:"clientState,omitempty"`
	Usage         []memberUsage `json:"usage"`
}

func sanitizeMemberClientState(raw string, online bool) string {
	if !online {
		return "offline"
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "evidence":
		return "evidence"
	case "refresh":
		return "refresh"
	case "waiting":
		return "waiting"
	case "uninstalled":
		return "uninstalled"
	case "offline":
		return "offline"
	default:
		return "online"
	}
}

type memberReport struct {
	Group         string                 `json:"group"`
	Now           int64                  `json:"now"`
	UploadAllowed bool                   `json:"uploadAllowed"`
	Pools         []memberPool           `json:"pools"`
	Members       []memberRow            `json:"members"`
	Limits        map[string]memberLimit `json:"limits,omitempty"`
}

type memberLimit struct {
	Reset     int64   `json:"reset"`
	CapacityX float64 `json:"capacityX,omitempty"`
	Estimate  float64 `json:"estimate,omitempty"`
}

func publicQuotaAudit(source *QuotaAudit, names map[string]string) *QuotaAudit {
	if source == nil {
		return nil
	}
	copy := *source
	copy.Members = append([]QuotaMember(nil), source.Members...)
	for index := range copy.Members {
		if label := names[copy.Members[index].Name]; label != "" {
			copy.Members[index].Name = label
		} else {
			copy.Members[index].Name = "成员"
		}
	}
	copy.Signals = append([]QuotaSignal(nil), source.Signals...)
	for index := range copy.Signals {
		if copy.Signals[index].Member == "" {
			continue
		}
		if label := names[copy.Signals[index].Member]; label != "" {
			copy.Signals[index].Member = label
		} else {
			copy.Signals[index].Member = "成员"
		}
	}
	return &copy
}

func (srv *Server) memberReport(access grant, now time.Time, includeAudit bool) (memberReport, error) {
	return srv.memberReportWithOptions(access, now, includeAudit, false)
}

func (srv *Server) memberReportWithOptions(access grant, now time.Time, includeAudit, includeMetrics bool) (memberReport, error) {
	rep, _, err := srv.memberReportWithDeviceOption(access, now, includeAudit, includeMetrics, false)
	return rep, err
}

func (srv *Server) memberReportWithDeviceOption(access grant, now time.Time, includeAudit, includeMetrics, includeDevicesJSON bool) (memberReport, int, error) {
	return srv.memberReportWithAllOptions(access, now, includeAudit, includeMetrics, includeDevicesJSON, false)
}

func (srv *Server) memberReportWithAllOptions(access grant, now time.Time, includeAudit, includeMetrics, includeDevicesJSON, includeEstimateMeta bool) (memberReport, int, error) {
	return srv.memberReportWithRecords(access, now, includeAudit, includeMetrics, includeDevicesJSON, includeEstimateMeta, false, false, nil)
}

func (srv *Server) memberReportWithRecords(access grant, now time.Time, includeAudit, includeMetrics, includeDevicesJSON, includeEstimateMeta, includeEarlyReset, includePresence bool, records map[string]authorization) (memberReport, int, error) {
	full, err := srv.report(access.group, now)
	if err != nil {
		return memberReport{}, 0, err
	}
	if includeMetrics {
		if snaps, snapErr := readQuotaSnapshots(srv.dir); snapErr == nil && len(snaps[access.group.Name]) > 0 {
			groupBook := directory{Name: access.group.Name, Families: []string{access.group.Name}}
			for _, person := range access.group.Members {
				groupBook.Customers = append(groupBook.Customers, Customer{
					Email:    person.Name,
					Family:   access.group.Name,
					ViewOnly: person.ViewOnly,
				})
			}
			fuseQuotaSnapshots(&full, groupBook, snaps[access.group.Name])
		}
	}
	specByName := make(map[string]memberSpec, len(access.group.Members))
	for _, person := range access.group.Members {
		specByName[person.Name] = person
	}
	interval := 0
	if includeAudit || includeMetrics {
		if policy, policyErr := srv.readPolicy(); policyErr == nil {
			interval = policy.IntervalSeconds
		}
	}
	audits := make(map[string]*QuotaAudit, len(full.Pools))
	observations := make(map[string][]QuotaObservation, len(full.Pools))
	joinAt := extractGroupJoinTimes(access.group, records)
	if includeAudit {
		inputs := make([]QuotaInput, 0, len(full.Pools))
		names := make([]string, 0, len(full.Pools))
		for index := range full.Pools {
			pool := &full.Pools[index]
			if pool.Reset <= full.Now || pool.Start == 0 {
				continue
			}
			pool.memberJoinAt = joinAt
			pool.ownerEmail = access.group.Owner
			srv.populatePoolAlignment(full.Group, pool)
			qIn := srv.quotaInput(full.Group, pool, srv.capacities[full.Group][pool.Name], interval)
			obs := mergeOfficialQuotaObservationsWithJoin(srv.dir, full.Group, pool, quotaObservations(qIn), joinAt, access.group.Owner)
			pool.Observations = obs
			annotateActiveReserveFiltered(srv.dir, full.Group, pool, joinAt, access.group.Owner)
			qIn.Observations = obs
			qIn.reserve = pool.reserve
			qIn.Owner = access.group.Owner
			qIn.MemberJoinAt = joinAt
			inputs = append(inputs, qIn)
			names = append(names, pool.Name)
		}
		for index, audit := range analyzeQuota(inputs) {
			audits[names[index]] = publicQuotaAudit(&audit, memberNames(access.group.Members))
		}
	}
	if includeMetrics {
		for index := range full.Pools {
			pool := &full.Pools[index]
			untriggered := pool.Used != nil && pool.Reset == 0
			if !untriggered && (pool.Reset <= full.Now || pool.Start == 0) {
				continue
			}
			for mIdx := range pool.Members {
				if spec, ok := specByName[pool.Members[mIdx].Name]; ok {
					effX, effPct, _, _ := effectiveMemberQuotaLimit(spec, pool.Reset)
					pool.Members[mIdx].QuotaLimitX = effX
					pool.Members[mIdx].QuotaLimitPct = effPct
				}
			}
			if !untriggered {
				pool.memberJoinAt = joinAt
				pool.ownerEmail = access.group.Owner
				srv.populatePoolAlignment(full.Group, pool)
				qIn := srv.quotaInput(full.Group, pool, srv.capacities[full.Group][pool.Name], interval)
				if obs := mergeOfficialQuotaObservationsWithJoin(srv.dir, full.Group, pool, quotaObservations(qIn), joinAt, access.group.Owner); len(obs) > 0 {
					observations[pool.Name] = obs
					pool.Observations = obs
				}
				annotateActiveReserveFiltered(srv.dir, full.Group, pool, joinAt, access.group.Owner)
				if len(joinAt) > 0 {
					qIn.Observations = pool.Observations
					qIn.reserve = pool.reserve
					qIn.Owner = access.group.Owner
					qIn.MemberJoinAt = joinAt
					auditList := analyzeQuota([]QuotaInput{qIn})
					if len(auditList) == 1 {
						pool.Audit = &auditList[0]
					}
				}
			}
			srv.enrichMemberMetrics(full.Group, pool)
			if pool.Estimate <= 0 {
				srv.applyPlanHistoryEstimateForPool(full.Group, pool, now, true)
			}
		}
	} else {
		for index := range full.Pools {
			pool := &full.Pools[index]
			if pool.Reset <= full.Now || pool.Start == 0 {
				continue
			}
			pool.memberJoinAt = joinAt
			pool.ownerEmail = access.group.Owner
			srv.populatePoolAlignment(full.Group, pool)
			applyEstimateToPool(pool, srv.resolvePoolEstimateLocal(full.Group, pool))
			if pool.Estimate <= 0 {
				srv.applyPlanHistoryEstimateForPool(full.Group, pool, now, false)
			}
		}
	}
	report := memberReport{Group: full.Group, Now: full.Now, UploadAllowed: !access.viewOnly, Pools: []memberPool{}, Members: []memberRow{}}
	members := make(map[string]int, len(access.group.Members))
	for index, person := range access.group.Members {
		name := person.Alias
		if name == "" {
			name = "成员 " + strconv.Itoa(index+1)
		}
		members[person.Name] = index
		row := memberRow{Name: name, You: person.Name == access.writer, ViewOnly: person.ViewOnly, Usage: []memberUsage{}}
		if includeMetrics {
			var effReset int64
			for _, pool := range full.Pools {
				if pool.Name == "Gemini" && pool.Reset > effReset {
					effReset = pool.Reset
				} else if effReset == 0 && pool.Reset > 0 {
					effReset = pool.Reset
				}
			}
			effX, effPct, _, _ := effectiveMemberQuotaLimit(person, effReset)
			row.QuotaLimitX = effX
			row.QuotaLimitPct = effPct
		}
		if includePresence {
			effInterval := interval
			if effInterval <= 0 {
				effInterval = defaultSyncSeconds
			}
			onlineVal := false
			stateVal := "uninstalled"
			var lastSeenVal int64
			if records != nil {
				rec := records[person.id(full.Group)]
				if primary := rec.primaryClientSlot(now, effInterval); primary != nil {
					_, _, st, lastSeen, online := primary.clientInfo(now, effInterval)
					onlineVal = online
					lastSeenVal = lastSeen
					stateVal = sanitizeMemberClientState(st, online)
				} else if summarySt, _ := rec.summaryState(now); summarySt == "pending" {
					stateVal = "waiting"
				} else if summarySt == "active" || summarySt == "expired" {
					stateVal = "offline"
				}
			}
			row.Online = &onlineVal
			row.LastSeen = lastSeenVal
			row.ClientState = stateVal
		}
		report.Members = append(report.Members, row)
	}
	for _, pool := range full.Pools {
		untriggered := includeMetrics && pool.Used != nil && pool.Reset == 0
		if !untriggered && (pool.Reset <= full.Now || pool.Start == 0) {
			continue
		}
		capacity := srv.capacities[full.Group][pool.Name]
		mp := memberPool{Name: pool.Name, Used: pool.Used, Read: pool.Read, Reset: pool.Reset}
		if includeAudit {
			mp.Audit = audits[pool.Name]
		}
		est := pool.Estimate
		if pool.EarlyResetCount > 0 && pool.SinglePoolEstimate > 0 {
			// Keep member-facing estimate anchored to the single post-reset pool so
			// agy-usage remaining% and share calculations stay self-consistent;
			// the combined cycle breakdown is conveyed via EstimateNote.
			est = pool.SinglePoolEstimate
		}
		if includeMetrics {
			mp.Start = pool.Start
			mp.SessionUsed = cloneFloat(pool.SessionUsed)
			mp.SessionReset = pool.SessionReset
			mp.CapacityX = capacity
			mp.Estimate = est
			if includeEstimateMeta && est > 0 {
				mp.EstimateBasis = pool.EstimateBasis
				mp.EstimateBias = pool.EstimateBias
				mp.EstimateNote = pool.EstimateNote
			}
			mp.AtRead = pool.AtRead
			mp.QuotaSource = pool.QuotaSource
			mp.QuotaReadAt = pool.QuotaReadAt
			mp.LastUsageAt = pool.LastUsageAt
			mp.QuotaBehindUsage = pool.QuotaBehindUsage
			mp.QuotaLagSeconds = pool.QuotaLagSeconds
			mp.Observations = observations[pool.Name]
			mp.UsageTimeline = pool.UsageTimeline
			if includeEarlyReset {
				mp.CycleStart = pool.CycleStart
				mp.EarlyResetCount = pool.EarlyResetCount
				mp.EarlyResetAt = pool.EarlyResetAt
				mp.EarlyResets = slices.Clone(pool.EarlyResets)
				mp.CycleObservations = pool.CycleObservations
				mp.CycleUsageTimeline = pool.CycleUsageTimeline
			}
		}
		report.Pools = append(report.Pools, mp)
		if capacity > 0 || est > 0 {
			if report.Limits == nil {
				report.Limits = make(map[string]memberLimit)
			}
			report.Limits[pool.Name] = memberLimit{Reset: pool.Reset, CapacityX: capacity, Estimate: est}
		}
		for _, person := range pool.Members {
			index, found := members[person.Name]
			if !found {
				continue
			}
			row := &report.Members[index]
			if includeMetrics && (person.QuotaLimitX > 0 || person.QuotaLimitPct > 0) {
				if row.QuotaLimitX == 0 {
					row.QuotaLimitX = person.QuotaLimitX
				}
				if row.QuotaLimitPct == 0 {
					row.QuotaLimitPct = person.QuotaLimitPct
				}
			}
			if includeMetrics && includeDevicesJSON && person.DeviceCount > row.DeviceCount {
				row.DeviceCount = person.DeviceCount
			}
			if person.At > 0 || (includeMetrics && len(person.Timeline) > 0) ||
				(includeMetrics && includeEarlyReset && (person.PreReset != nil || len(person.CycleTimeline) > 0)) {
				if includeMetrics {
					mu := memberUsage{
						Pool:              pool.Name,
						At:                person.At,
						TotalTokens:       person.TotalTokens,
						EstimatedTokens:   person.EstimatedTokens,
						WindowPct:         cloneFloat(person.WindowPct),
						WindowPctBasis:    person.WindowPctBasis,
						SharePct:          cloneFloat(person.SharePct),
						TimelineSource:    person.TimelineSource,
						Timeline:          person.Timeline,
						QuotaLimitX:       person.QuotaLimitX,
						QuotaLimitPct:     person.QuotaLimitPct,
						QuotaLimitUsedPct: cloneFloat(person.QuotaLimitUsedPct),
						OverQuotaLimit:    person.OverQuotaLimit,
						Amount:            cloneAmount(person.Amount),
					}
					if includeDevicesJSON && person.DeviceCount > 0 {
						mu.DeviceCount = person.DeviceCount
					}
					if includeEarlyReset {
						if person.PreReset != nil {
							pre := cloneAmount(*person.PreReset)
							mu.PreReset = &pre
						}
						mu.PreResetTokens = person.PreResetTokens
						mu.PreResetEstimatedTokens = person.PreResetEstimatedTokens
						mu.CycleTimeline = person.CycleTimeline
					}
					row.Usage = append(row.Usage, mu)
				} else {
					row.Usage = append(row.Usage, memberUsage{Pool: pool.Name, At: person.At, Amount: stripAmountTokens(person.Amount)})
				}
			}
		}
	}
	myDeviceCount := 0
	for _, pool := range full.Pools {
		for _, person := range pool.Members {
			if person.Name == access.writer && person.DeviceCount > myDeviceCount {
				myDeviceCount = person.DeviceCount
			}
		}
	}
	return report, myDeviceCount, nil
}

func memberNames(people []memberSpec) map[string]string {
	names := make(map[string]string, len(people))
	for index, person := range people {
		label := person.Alias
		if label == "" {
			label = "成员 " + strconv.Itoa(index+1)
		}
		names[person.Name] = label
	}
	return names
}
