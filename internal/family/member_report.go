package family

import (
	"strconv"
	"time"
)

type memberPool struct {
	Name  string   `json:"name"`
	Used  *float64 `json:"used,omitempty"`
	Read  int64    `json:"read"`
	Reset int64    `json:"reset"`
}

type memberUsage struct {
	Pool string `json:"pool"`
	At   int64  `json:"at"`
	Amount
}

type memberRow struct {
	Name     string        `json:"name"`
	You      bool          `json:"you,omitempty"`
	ViewOnly bool          `json:"viewOnly,omitempty"`
	Usage    []memberUsage `json:"usage"`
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

func (srv *Server) memberReport(access grant, now time.Time) (memberReport, error) {
	full, err := srv.report(access.group, now)
	if err != nil {
		return memberReport{}, err
	}
	report := memberReport{Group: full.Group, Now: full.Now, UploadAllowed: !access.viewOnly, Pools: []memberPool{}, Members: []memberRow{}}
	members := make(map[string]int, len(access.group.Members))
	for index, person := range access.group.Members {
		name := person.Alias
		if name == "" {
			name = "成员 " + strconv.Itoa(index+1)
		}
		members[person.Name] = index
		report.Members = append(report.Members, memberRow{Name: name, You: person.Name == access.writer, ViewOnly: person.ViewOnly, Usage: []memberUsage{}})
	}
	for _, pool := range full.Pools {
		if pool.Reset <= full.Now || pool.Start == 0 {
			continue
		}
		report.Pools = append(report.Pools, memberPool{pool.Name, pool.Used, pool.Read, pool.Reset})
		capacity := srv.capacities[full.Group][pool.Name]
		if capacity > 0 || pool.Estimate > 0 {
			if report.Limits == nil {
				report.Limits = make(map[string]memberLimit)
			}
			report.Limits[pool.Name] = memberLimit{Reset: pool.Reset, CapacityX: capacity, Estimate: pool.Estimate}
		}
		for _, person := range pool.Members {
			index, found := members[person.Name]
			if found && person.At > 0 {
				row := &report.Members[index]
				row.Usage = append(row.Usage, memberUsage{Pool: pool.Name, At: person.At, Amount: person.Amount})
			}
		}
	}
	return report, nil
}
