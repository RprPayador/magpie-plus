package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

//go:embed panel.html
var familyPanel string

const panelURI = "ui://agy-usage/family.html"
const panelMIME = "text/html;profile=mcp-app"

type commandReport struct {
	Local       reportStatus  `json:"local"`
	Report      *familyReport `json:"report,omitempty"`
	ReportState string        `json:"reportState,omitempty"`
}

type panelResult struct {
	commandReport
	Personal []personalWindow      `json:"personal"`
	Limits   map[string]panelLimit `json:"limits,omitempty"`
}

type panelLimit struct {
	Reset     int64   `json:"reset"`
	CapacityX float64 `json:"capacityX,omitempty"`
	Estimate  float64 `json:"estimate,omitempty"`
}

type panelReport struct {
	familyReport
	Limits map[string]panelLimit `json:"limits,omitempty"`
}

func (member membership) panelReport(ctx context.Context) (panelReport, error) {
	headers := map[string]string{"Accept": reportMediaType, "X-Magpie-Family-Limits": "1"}
	response, err := member.raw(ctx, http.MethodPost, "/v1/check", member.Upload, nil, headers)
	if err != nil {
		return panelReport{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return panelReport{}, offline
	}
	if response.Header.Get("Content-Type") != reportMediaType {
		return panelReport{}, reportUnavailable
	}
	var report panelReport
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(body) > limit || !strict(body, &report) || report.Group == "" || report.Now <= 0 ||
		len(report.Members) == 0 || len(report.Members) > 64 || len(report.Pools) > 32 || len(report.Limits) > 32 {
		return panelReport{}, reportUnavailable
	}
	return report, nil
}

func localResult(status reportStatus) panelResult {
	return panelResult{commandReport: commandReport{Local: status}, Personal: []personalWindow{}}
}

func (dirs paths) panelStatus() panelResult {
	return dirs.readReport(true)
}

func (dirs paths) readReport(withPersonal bool) panelResult {
	member, status := dirs.loadStatus()
	result := localResult(status)
	if member == (membership{}) {
		return result
	}
	login := dirs.login()
	if !member.Permit.matches(login, time.Now().UnixMilli()) {
		result.ReportState = "identity"
		if member.Permit.Until <= time.Now().UnixMilli() {
			result.ReportState = "expired"
		}
		return result
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var report familyReport
	var limits map[string]panelLimit
	var err error
	if withPersonal {
		var detail panelReport
		detail, err = member.panelReport(ctx)
		report, limits = detail.familyReport, detail.Limits
	} else {
		report, err = member.report(ctx)
	}
	if err == nil && withPersonal {
		result.Personal = dirs.personal(member, login, &report, time.Now().UnixMilli(), result.Local.Interval)
	}
	if err == nil {
		err = dirs.guard(member, login, time.Now())
	}
	if err != nil {
		result.Personal = []personalWindow{}
		result.ReportState = err.Error()
		return result
	}
	result.Report = &report
	result.Limits = limits
	return result
}

type panelAction struct {
	Op      string `json:"op"`
	Invite  string `json:"invite"`
	Scope   scope  `json:"scope"`
	Consent bool   `json:"consent"`
	History bool   `json:"history"`
}

func (dirs paths) panelAction(input panelAction) panelResult {
	switch input.Op {
	case "status", "":
		return dirs.panelStatus()
	case "sync":
		status := dirs.syncRun(true)
		result := dirs.panelStatus()
		result.Local = status
		return result
	case "join":
		if input.Scope.Gateway {
			return localResult(reportStatus{State: "invite"})
		}
		selection := input.Scope
		if selection == (scope{}) {
			selection = scope{CLI: true, Desktop: true}
		}
		status, err := dirs.join(input.Invite, selection)
		if err != nil {
			status.State = err.Error()
			return localResult(status)
		}
		dirs.startWatch()
		return dirs.panelStatus()
	case "leave":
		return localResult(dirs.stopWithConsent(input.Consent))
	default:
		return localResult(reportStatus{State: "invite"})
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func servePanel(dirs paths, input io.Reader, output io.Writer) {
	lines := bufio.NewScanner(input)
	lines.Buffer(make([]byte, 4096), 256<<10)
	send := json.NewEncoder(output)
	for lines.Scan() {
		var request rpcRequest
		var response rpcResponse
		response.JSONRPC, response.ID = "2.0", json.RawMessage("null")
		if json.Unmarshal(lines.Bytes(), &request) != nil {
			response.Error = &rpcError{Code: -32700, Message: "Invalid JSON"}
		} else if request.JSONRPC != "2.0" || request.Method == "" {
			response.Error = &rpcError{Code: -32600, Message: "Invalid request"}
		} else if len(request.ID) == 0 {
			continue
		} else {
			response.ID = request.ID
			response.Result, response.Error = dirs.handlePanelRPC(request)
		}
		if send.Encode(response) != nil {
			return
		}
	}
}

func panelResource() map[string]any {
	return map[string]any{"uri": panelURI, "name": "家庭组用量", "mimeType": panelMIME}
}

func panelTools() []map[string]any {
	empty := map[string]any{"type": "object", "additionalProperties": false}
	entry := map[string]any{
		"name": "family_usage", "title": "家庭组用量", "description": "打开当前家庭的用量面板。",
		"inputSchema": empty, "annotations": map[string]bool{"readOnlyHint": true},
		"_meta": map[string]any{
			"ui": map[string]any{"resourceUri": panelURI, "visibility": []string{"app"}},
			"com.google.antigravity/ui": map[string]any{"entrypoints": []map[string]string{
				{"type": "global", "title": "家庭组用量"}, {"type": "aux_pane", "title": "家庭组用量"},
			}},
		},
	}
	local := map[string]any{
		"name": "family_panel_action", "description": "在家庭组用量页面查看或管理本机授权。",
		"inputSchema": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"op"}, "properties": map[string]any{
			"op":    map[string]any{"type": "string", "enum": []string{"status", "sync", "join", "leave"}},
			"scope": map[string]string{"type": "object"}, "invite": map[string]string{"type": "string"},
			"consent": map[string]string{"type": "boolean"}, "history": map[string]string{"type": "boolean"},
		}},
		"_meta": map[string]any{"ui": map[string]any{"visibility": []string{"app"}}},
	}
	return []map[string]any{entry, local}
}

func (dirs paths) handlePanelRPC(request rpcRequest) (any, *rpcError) {
	bad := &rpcError{Code: -32602, Message: "Invalid parameters"}
	switch request.Method {
	case "initialize":
		var args struct {
			Version string `json:"protocolVersion"`
		}
		if json.Unmarshal(request.Params, &args) != nil {
			return nil, bad
		}
		switch args.Version {
		case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25", "2026-01-26":
		default:
			args.Version = "2025-11-25"
		}
		return map[string]any{"protocolVersion": args.Version, "serverInfo": map[string]string{"name": "agy-family-usage", "version": version},
			"capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}}}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": panelTools()}, nil
	case "resources/list":
		return map[string]any{"resources": []any{panelResource()}}, nil
	case "resources/templates/list":
		return map[string]any{"resourceTemplates": []any{}}, nil
	case "resources/read":
		var args struct {
			URI string `json:"uri"`
		}
		if json.Unmarshal(request.Params, &args) != nil || args.URI != panelURI {
			return nil, bad
		}
		content := panelResource()
		delete(content, "name")
		content["text"] = familyPanel
		return map[string]any{"contents": []any{content}}, nil
	case "tools/call":
		var args struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(request.Params, &args) != nil {
			return nil, bad
		}
		content := []map[string]string{{"type": "text", "text": "家庭组用量"}}
		if args.Name == "family_usage" {
			return map[string]any{"content": content}, nil
		}
		var action panelAction
		if args.Name != "family_panel_action" || !strict(args.Arguments, &action) {
			return nil, bad
		}
		return map[string]any{"content": content, "structuredContent": dirs.panelAction(action)}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "Method not found"}
	}
}
