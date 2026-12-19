package family

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/steady"
)

type Term struct {
	Start   string `json:"start"`
	End     string `json:"end"`
	Fen     int64  `json:"fen"`
	Product string `json:"product,omitempty"`
}

type Customer struct {
	Email      string `json:"email"`
	Salutation string `json:"salutation,omitempty"`
	Contact    string `json:"contact,omitempty"`
	Source     string `json:"source"`
	Intent     string `json:"intent"`
	Note       string `json:"note"`
	Terms      []Term `json:"terms"`
	Family     string `json:"family,omitempty"`
	Alias      string `json:"alias,omitempty"`
	ViewOnly   bool   `json:"viewOnly,omitempty"`
	Membership string `json:"membership,omitempty"`
}

func (customer Customer) person() memberSpec {
	return memberSpec{Name: customer.Email, Alias: customer.Alias, ViewOnly: customer.ViewOnly, Membership: customer.Membership}
}

type AdminRequest struct {
	Action          string            `json:"action"`
	Name            string            `json:"name,omitempty"`
	Revision        int               `json:"revision"`
	Email           string            `json:"email,omitempty"`
	Salutation      *string           `json:"salutation,omitempty"`
	Contact         *string           `json:"contact,omitempty"`
	OrderStart      string            `json:"orderStart,omitempty"`
	LedgerOnly      bool              `json:"ledgerOnly,omitempty"`
	Source          string            `json:"source,omitempty"`
	Intent          string            `json:"intent,omitempty"`
	Note            string            `json:"note,omitempty"`
	Term            Term              `json:"term"`
	Family          *string           `json:"family,omitempty"`
	Alias           *string           `json:"alias,omitempty"`
	ViewOnly        *bool             `json:"viewOnly,omitempty"`
	History         bool              `json:"history,omitempty"`
	IntervalSeconds int               `json:"intervalSeconds,omitempty"`
	AutoUpgrade     *bool             `json:"autoUpgrade,omitempty"`
	Client          string            `json:"client,omitempty"`
	Version         string            `json:"version,omitempty"`
	Selections      map[string]string `json:"selections,omitempty"`
	Pool            string            `json:"pool,omitempty"`
	CapacityX       *float64          `json:"capacityX,omitempty"`
}

type directory struct {
	Name       string                        `json:"name"`
	Revision   int                           `json:"revision"`
	Customers  []Customer                    `json:"customers"`
	Families   []string                      `json:"families"`
	Capacities map[string]map[string]float64 `json:"capacities,omitempty"`
}

type AdminResult struct {
	directory
	Invite     string                  `json:"invite,omitempty"`
	Access     map[string]string       `json:"access"`
	Until      map[string]int64        `json:"until"`
	Usage      map[string]float64      `json:"usage"`
	Reported   map[string]int64        `json:"reported"`
	Incomplete map[string]bool         `json:"incomplete"`
	Policy     PolicyStatus            `json:"policy"`
	Clients    map[string]ClientStatus `json:"clients"`
}

type AdminReports struct {
	Reports  []Report `json:"reports"`
	Revision int      `json:"revision,omitempty"`
}

type Managed struct {
	mu       sync.RWMutex
	dir, key string
	book     directory
	service  *Server
}

const adminMediaType = "application/vnd.magpie.family-admin+json"
const auditMediaType = "application/vnd.magpie.family-audit+json"

func NewManaged(dir string) (*Managed, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "admin.key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = []byte(randomKey())
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, err = file.Write(key)
		if closeErr := file.Close(); err != nil || closeErr != nil {
			return nil, errUnavailable
		}
	} else if err != nil {
		return nil, err
	}
	manager := &Managed{dir: dir, key: strings.TrimSpace(string(key)), book: directory{Families: []string{}}}
	if !validHex(manager.key, 64) {
		return nil, ErrDenied
	}
	raw, err := os.ReadFile(filepath.Join(dir, "customers.json"))
	if errors.Is(err, os.ErrNotExist) {
		return manager, nil
	}
	if err != nil {
		return nil, errUnavailable
	}
	var stored directory
	if decode(raw, &stored) != nil {
		return nil, errUnavailable
	}
	if stored.Families == nil {
		stored.Families = []string{}
		if !validName(stored.Name) {
			return nil, errUnavailable
		}
		stored.Families = append(stored.Families, stored.Name)
		for index := range stored.Customers {
			stored.Customers[index].Family = stored.Name
		}
	}
	manager.book = stored
	manager.service, err = manager.build(manager.book)
	return manager, err
}

func viewerKey(key string) string { return digest("family-view:" + key) }

func (manager *Managed) build(book directory) (*Server, error) {
	groups := make(map[string]*group, len(book.Families))
	for _, name := range book.Families {
		if !validName(name) || strings.ContainsRune(name, '@') || groups[name] != nil {
			return nil, ErrDenied
		}
		groups[name] = &group{Name: name}
	}
	if book.Name != "" && groups[book.Name] == nil || len(groups) > 64 {
		return nil, ErrDenied
	}
	if first := groups[book.Name]; first != nil {
		first.Viewers = []string{digest(viewerKey(manager.key))}
	}
	var configured []group
	for _, customer := range book.Customers {
		if len(customer.Terms) == 0 || identityTag("validate", customer.Email) == "" {
			return nil, ErrDenied
		}
		if customer.Family != "" {
			current := groups[customer.Family]
			if current == nil {
				return nil, ErrDenied
			}
			current.Members = append(current.Members, customer.person())
		}
	}
	for _, current := range groups {
		if len(current.Members) != 0 {
			configured = append(configured, *current)
		}
	}
	if len(configured) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(configured)
	if err != nil {
		return nil, err
	}
	service, err := NewServer(raw, manager.dir)
	if err != nil {
		return nil, err
	}
	service.capacities = book.Capacities
	return service, nil
}

func (manager *Managed) serveReports(rw http.ResponseWriter, req *http.Request) {
	rw.Header().Set("Cache-Control", "no-store")
	if req.Method != http.MethodGet || req.URL.RawQuery != "" || req.URL.ForceQuery ||
		len(req.Header.Values("Origin")) != 0 || len(req.Header.Values("Authorization")) != 1 ||
		!hmac.Equal([]byte(req.Header.Get("Authorization")), []byte("Bearer "+manager.key)) {
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	manager.mu.RLock()
	book, service := manager.book, manager.service
	manager.mu.RUnlock()
	now := time.Now()
	if service != nil {
		now = service.Now()
	}
	result := AdminReports{Reports: make([]Report, 0, len(book.Families))}
	withAudit := req.Header.Get("Accept") == auditMediaType
	var inputs []QuotaInput
	var targets []*Pool
	var interval int
	if withAudit {
		result.Revision = book.Revision
		if service != nil {
			if policy, err := service.readPolicy(); err == nil {
				interval = policy.IntervalSeconds
			}
		}
	}
	for _, name := range book.Families {
		report := Report{Basis: Basis, Group: name, Now: now.UnixMilli(), Pools: []Pool{}, Setup: "members"}
		if service != nil && service.groups[name] != nil {
			var err error
			report, err = service.report(service.groups[name], now)
			if err != nil {
				rw.WriteHeader(http.StatusInternalServerError)
				return
			}
			if withAudit {
				for index := range report.Pools {
					pool := &report.Pools[index]
					inputs = append(inputs, service.quotaInput(name, pool, book.Capacities[name][pool.Name], interval))
					targets = append(targets, pool)
				}
			}
		}
		result.Reports = append(result.Reports, report)
	}
	if len(inputs) > 0 {
		audits := analyzeQuota(inputs)
		for index, pool := range targets {
			pool.Audit = &audits[index]
			pool.Observations = quotaObservations(inputs[index])
		}
	}
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(result)
}

func (manager *Managed) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/v1/admin/reports" {
		manager.serveReports(rw, req)
		return
	}
	rw.Header().Set("Cache-Control", "no-store")
	if req.URL.Path == "/v1/update" && req.Method == http.MethodGet {
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		manager.mu.RLock()
		service := manager.service
		if service == nil {
			manager.mu.RUnlock()
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		file, modified := service.openUpdate(rw, req)
		manager.mu.RUnlock()
		sendUpdate(rw, req, file, modified)
		return
	}
	if req.URL.Path != "/v1/admin" {
		upload := readUpload(rw, req)
		if upload == nil {
			upload = readPolicyRequest(rw, req)
		}
		manager.mu.RLock()
		defer manager.mu.RUnlock()
		if manager.service == nil || req.URL.Path == "/v1/report" && manager.service.groups[manager.book.Name] == nil {
			if req.Method != http.MethodGet || req.URL.Path != "/v1/report" || req.URL.RawQuery != "" || req.URL.ForceQuery ||
				len(req.Header.Values("Origin")) != 0 || len(req.Header.Values("Authorization")) != 1 ||
				!hmac.Equal([]byte(req.Header.Get("Authorization")), []byte("Bearer "+viewerKey(manager.key))) {
				rw.WriteHeader(http.StatusForbidden)
				return
			}
			setup := "members"
			if manager.book.Name == "" {
				setup = "group"
			}
			rw.Header().Set("Content-Type", "application/json")
			json.NewEncoder(rw).Encode(Report{Basis: Basis, Now: time.Now().UnixMilli(), Group: manager.book.Name, Pools: []Pool{}, Setup: setup})
			return
		}
		manager.service.serve(rw, req, upload)
		return
	}
	if req.Method != "POST" || req.URL.RawQuery != "" || req.URL.ForceQuery || len(req.Header.Values("Origin")) != 0 || req.Header.Get("Content-Type") != "application/json" ||
		len(req.Header.Values("Authorization")) != 1 || !hmac.Equal([]byte(req.Header.Get("Authorization")), []byte("Bearer "+manager.key)) {
		rw.WriteHeader(403)
		return
	}
	var input AdminRequest
	body, err := io.ReadAll(http.MaxBytesReader(rw, req.Body, 8192))
	if err != nil || decode(body, &input) != nil {
		rw.WriteHeader(400)
		return
	}
	manager.mu.Lock()
	extended := req.Header.Get("Accept") == adminMediaType
	if !extended && input.Action != "list" && !manager.legacyRequest(&input) {
		manager.mu.Unlock()
		rw.WriteHeader(http.StatusConflict)
		return
	}
	result, err := manager.handle(input)
	manager.mu.Unlock()
	if err != nil {
		rw.WriteHeader(409)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	if extended {
		json.NewEncoder(rw).Encode(result)
	} else {
		json.NewEncoder(rw).Encode(result.legacy())
	}
}

func (manager *Managed) legacyRequest(input *AdminRequest) bool {
	if input.Salutation != nil || input.Contact != nil || input.OrderStart != "" || input.LedgerOnly {
		return false
	}
	if input.Family != nil || input.Alias != nil || input.ViewOnly != nil || input.History || input.Term.Product != "" ||
		input.IntervalSeconds != 0 || input.AutoUpgrade != nil || input.Client != "" || input.Version != "" || len(input.Selections) != 0 {
		return false
	}
	switch input.Action {
	case "create":
		return manager.book.Name == ""
	case "add":
		return manager.book.Name != ""
	case "edit", "renew", "invite", "revoke":
	default:
		return false
	}
	email := strings.ToLower(strings.TrimSpace(input.Email))
	for _, customer := range manager.book.Customers {
		if customer.Email == email && customer.Family == manager.book.Name {
			if input.Action == "edit" && len(customer.Terms) > 0 {
				input.Term.Product = customer.Terms[len(customer.Terms)-1].Product
			}
			return true
		}
	}
	return false
}

func (result AdminResult) legacy() map[string]any {
	type order struct {
		Start string `json:"start"`
		End   string `json:"end"`
		Fen   int64  `json:"fen"`
	}
	type row struct {
		Email  string  `json:"email"`
		Source string  `json:"source"`
		Intent string  `json:"intent"`
		Note   string  `json:"note"`
		Terms  []order `json:"terms"`
	}
	var customers []row
	access, until, usage := map[string]string{}, map[string]int64{}, map[string]float64{}
	for _, customer := range result.Customers {
		if customer.Family == "" || customer.Family != result.Name {
			continue
		}
		item := row{Email: customer.Email, Source: customer.Source, Intent: customer.Intent, Note: customer.Note}
		for _, term := range customer.Terms {
			item.Terms = append(item.Terms, order{Start: term.Start, End: term.End, Fen: term.Fen})
		}
		customers = append(customers, item)
		if state, present := result.Access[customer.Email]; present {
			access[customer.Email] = state
		}
		if expiration, present := result.Until[customer.Email]; present {
			until[customer.Email] = expiration
		}
		if amount, present := result.Usage[customer.Email]; present {
			usage[customer.Email] = amount
		}
	}
	body := map[string]any{"name": result.Name, "revision": result.Revision, "customers": customers, "access": access, "until": until, "usage": usage}
	if result.Invite != "" {
		body["invite"] = result.Invite
	}
	return body
}

func (manager *Managed) handle(input AdminRequest) (AdminResult, error) {
	result := AdminResult{Access: map[string]string{}, Until: map[string]int64{}, Usage: map[string]float64{},
		Reported: map[string]int64{}, Incomplete: map[string]bool{}, Clients: map[string]ClientStatus{}}
	book := manager.book
	email := strings.ToLower(strings.TrimSpace(input.Email))
	index := -1
	for pos, customer := range book.Customers {
		if customer.Email == email {
			index = pos
		}
	}
	if input.Action != "list" && input.Revision != book.Revision {
		return result, ErrDenied
	}
	switch input.Action {
	case "list":
	case "policy":
		service := &Server{dir: manager.dir}
		policy, err := service.readPolicy()
		if err != nil {
			return result, err
		}
		if input.IntervalSeconds != 0 {
			if input.IntervalSeconds < minSyncSeconds || input.IntervalSeconds > maxSyncSeconds {
				return result, ErrDenied
			}
			policy.IntervalSeconds = input.IntervalSeconds
		}
		if input.AutoUpgrade != nil {
			policy.AutoUpgrade = *input.AutoUpgrade
		}
		for client, version := range input.Selections {
			if !validUpdateClient(client) || version != "" && policy.release(client, version) == nil {
				return result, ErrDenied
			}
			if version == "" {
				delete(policy.Selected, client)
			} else {
				policy.Selected[client] = version
			}
		}
		if err := service.writePolicy(policy); err != nil {
			return result, err
		}
	case "upgrade", "cancel-upgrade":
		if index < 0 || manager.service == nil || book.Customers[index].Family == "" {
			return result, ErrDenied
		}
		policy, err := manager.service.readPolicy()
		if err != nil {
			return result, err
		}
		id := book.Customers[index].person().id(book.Customers[index].Family)
		if input.Action == "cancel-upgrade" {
			delete(policy.Targets, id)
		} else {
			records, unlock, err := manager.service.lockAccess()
			if err != nil {
				return result, err
			}
			member := records[id]
			unlock()
			if !member.Permit.active(manager.service.Now()) || member.Upload == "" || member.Client != input.Client ||
				policy.release(input.Client, input.Version) == nil || compareUpdateVersions(input.Version, member.Version) <= 0 {
				return result, ErrDenied
			}
			policy.Targets[id] = policyTarget{Client: input.Client, Version: input.Version}
		}
		if manager.service.writePolicy(policy) != nil {
			return result, errUnavailable
		}
	case "create", "add", "edit", "renew", "profile", "capacity":
		if input.Action == "capacity" {
			if !slices.Contains(book.Families, input.Name) || !validPool(input.Pool) || input.CapacityX == nil ||
				!(*input.CapacityX >= 0 && *input.CapacityX <= 10000) {
				return result, ErrDenied
			}
			book.Capacities = updatedCapacities(book.Capacities, input.Name, input.Pool, *input.CapacityX)
		} else if input.Action == "create" {
			if !validName(input.Name) || slices.Contains(book.Families, input.Name) {
				return result, ErrDenied
			}
			book.Families = append(slices.Clone(book.Families), input.Name)
			if book.Name == "" {
				book.Name = input.Name
			}
		} else {
			term := input.Term
			start, errStart := time.Parse("2006-01-02", term.Start)
			end, errEnd := time.Parse("2006-01-02", term.End)
			if !validName(email) || identityTag("validate", email) == "" || !validName(input.Source) ||
				!validName(input.Intent) || len(input.Note) > 1200 ||
				input.Salutation != nil && len(*input.Salutation) > 120 || input.Contact != nil && len(*input.Contact) > 480 ||
				input.Action != "profile" && (errStart != nil || errEnd != nil || !end.After(start) ||
					term.Fen < 0 || term.Fen > 100000000 || term.Product != "" && !validName(term.Product)) ||
				(index < 0) != (input.Action == "add") || index < 0 && len(book.Customers) >= 1024 {
				return result, ErrDenied
			}
			book.Customers = append([]Customer(nil), book.Customers...)
			if index < 0 {
				index = len(book.Customers)
				book.Customers = append(book.Customers, Customer{Email: email, Family: book.Name})
			}
			customer := &book.Customers[index]
			customer.Source, customer.Intent, customer.Note = input.Source, input.Intent, input.Note
			if input.Salutation != nil {
				customer.Salutation = strings.TrimSpace(*input.Salutation)
			}
			if input.Contact != nil {
				customer.Contact = strings.TrimSpace(*input.Contact)
			}
			if input.Family != nil && customer.Family != *input.Family {
				customer.Family, customer.Membership = *input.Family, randomKey()
			}
			if input.Alias != nil {
				if *input.Alias != "" && (!validName(*input.Alias) || strings.ContainsRune(*input.Alias, '@')) {
					return result, ErrDenied
				}
				customer.Alias = *input.Alias
			}
			if input.ViewOnly != nil {
				customer.ViewOnly = *input.ViewOnly
			}
			if input.Action != "profile" {
				terms := slices.Clone(customer.Terms)
				position := len(terms)
				if input.Action == "edit" {
					position--
					if input.OrderStart != "" {
						position = slices.IndexFunc(terms, func(order Term) bool { return order.Start == input.OrderStart })
					}
					if position < 0 {
						return result, ErrDenied
					}
					terms = slices.Delete(terms, position, position+1)
				}
				if len(terms) >= 120 || position > 0 && terms[position-1].End > term.Start ||
					position < len(terms) && term.End > terms[position].Start {
					return result, ErrDenied
				}
				customer.Terms = slices.Insert(terms, position, term)
			}
		}
		book.Revision++
		service, err := manager.build(book)
		if err != nil {
			return result, err
		}
		raw, err := json.Marshal(book)
		if err != nil || steady.WriteFile(filepath.Join(manager.dir, "customers.json"), raw, 0600) != nil {
			return result, errUnavailable
		}
		manager.book, manager.service = book, service
	case "invite", "revoke":
		if index < 0 || manager.service == nil || book.Customers[index].Family == "" {
			return result, ErrDenied
		}
		customer := book.Customers[index]
		id := customer.person().id(customer.Family)
		var err error
		if input.Action == "invite" {
			result.Invite, err = manager.service.issue(id, email, false, input.History && !customer.ViewOnly)
		} else {
			err = manager.service.revoke(id)
		}
		if err != nil {
			return result, err
		}
	default:
		return result, ErrDenied
	}
	result.directory = manager.book
	result.Capacities = nil
	service := &Server{dir: manager.dir}
	policy, err := service.readPolicy()
	if err != nil {
		return result, err
	}
	result.Policy = policy.status()
	if manager.service == nil {
		return result, nil
	}
	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		return result, err
	}
	defer unlock()
	now := manager.service.Now()
	for _, customer := range book.Customers {
		id := customer.person().id(customer.Family)
		record := records[id]
		switch {
		case record.Upload != "" && record.Permit.active(now):
			result.Access[customer.Email] = "active"
			result.Until[customer.Email] = record.Permit.Until
		case record.Expires > now.UnixMilli():
			result.Access[customer.Email] = "pending"
		case record.Permit.From != 0:
			result.Access[customer.Email] = "expired"
		}
		if record.Client != "" {
			client := ClientStatus{Client: record.Client, Version: record.Version, State: record.State, LastSeen: record.LastSeen}
			if target := policy.selected(record.Client); policy.release(record.Client, target) != nil &&
				record.Permit.active(now) && compareUpdateVersions(target, record.Version) > 0 {
				client.Available = target
			}
			client.TargetVersion = policy.target(id, record)
			client.UpgradePending = policy.offer(id, record) != nil && record.Permit.active(now)
			client.ManualTarget = policy.manual(id, record) && client.UpgradePending
			if now.UnixMilli()-record.LastSeen > int64(2*policy.IntervalSeconds)*1000 {
				client.State = "offline"
			}
			result.Clients[customer.Email] = client
		} else if record.PlusVersion != "" {
			client := ClientStatus{Client: "magpie-plus", Version: record.PlusVersion, State: record.PlusState, LastSeen: record.PlusSeen}
			if now.UnixMilli()-record.PlusSeen > int64(2*policy.IntervalSeconds)*1000 {
				client.State = "offline"
			}
			result.Clients[customer.Email] = client
		}
	}
	if input.LedgerOnly {
		return result, nil
	}
	for _, current := range manager.service.groups {
		report, err := manager.service.report(current, now)
		if err != nil {
			return result, err
		}
		for _, pool := range report.Pools {
			if pool.Reset <= now.UnixMilli() {
				continue
			}
			for _, member := range pool.Members {
				if member.Coverage == "exempt" {
					continue
				}
				if member.At > 0 {
					result.Usage[member.Name] += member.USD()
					result.Reported[member.Name] = max(result.Reported[member.Name], member.At)
					result.Incomplete[member.Name] = result.Incomplete[member.Name] || member.Incomplete
				}
			}
		}
	}
	return result, nil
}

func Admin(ctx context.Context, address, key string, input AdminRequest) (AdminResult, error) {
	var result AdminResult
	home, err := appdir.Home()
	if err != nil {
		return result, err
	}
	path := filepath.Join(home, ".magpie-family.json")
	unlock, held := filelock.Lock(path+".lock", filelock.Wait)
	if !held {
		return result, errUnavailable
	}
	defer unlock()
	client, err := Load()
	if err != nil {
		return result, err
	}
	connect := key != ""
	if connect {
		base, err := serverBase(address)
		if err != nil || input.Action != "list" || !validHex(key, 64) || client.base != "" && client.base != base || client.view != "" && client.view != viewerKey(key) {
			return result, ErrDenied
		}
		client.base, client.admin, client.view = base, key, viewerKey(key)
	}
	if client.admin == "" {
		return result, ErrDenied
	}
	body, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	res, err := client.request(ctx, "POST", "/v1/admin", client.admin, body)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil || res.StatusCode != 200 || decode(raw, &result) != nil {
		return result, errUnavailable
	}
	if connect && client.save(path) != nil {
		return result, errUnavailable
	}
	if result.Invite != "" {
		address := client.base
		if client.memberURL != "" {
			address = client.memberURL
			if client.memberCert != "" {
				result.Invite += "." + client.memberCert
			}
		}
		result.Invite = address + "#" + result.Invite
	}
	return result, nil
}
