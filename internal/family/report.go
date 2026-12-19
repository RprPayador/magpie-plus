package family

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"
)

const (
	Basis        = "agy-bound-week-usd-v3"
	Week         = 7 * 24 * time.Hour
	weekMS       = int64(Week / time.Millisecond)
	historyLimit = 4
)

type Amount struct {
	Input      float64       `json:"input"`
	Output     float64       `json:"output"`
	Cache      float64       `json:"cache"`
	Unpriced   int           `json:"unpriced"`
	Incomplete bool          `json:"incomplete,omitempty"`
	Overlap    bool          `json:"overlap,omitempty"`
	Retained   bool          `json:"retained,omitempty"`
	Models     []ModelAmount `json:"models,omitempty"`
}

type ModelAmount struct {
	Model string `json:"model"`
	Amount
}

func (amount Amount) USD() float64 { return amount.Input + amount.Output + amount.Cache }

func (amount *Amount) addModel(model string, part Amount) {
	if model == "" || part.USD() == 0 && part.Unpriced == 0 {
		return
	}
	for index := range amount.Models {
		if amount.Models[index].Model == model {
			amount.Models[index].Input += part.Input
			amount.Models[index].Output += part.Output
			amount.Models[index].Cache += part.Cache
			amount.Models[index].Unpriced += part.Unpriced
			amount.Models[index].Incomplete = amount.Models[index].Incomplete || part.Incomplete
			amount.Models[index].Overlap = amount.Models[index].Overlap || part.Overlap
			return
		}
	}
	part.Models = nil
	amount.Models = append(amount.Models, ModelAmount{Model: model, Amount: part})
}

func (amount *Amount) add(other Amount) {
	amount.Input += other.Input
	amount.Output += other.Output
	amount.Cache += other.Cache
	amount.Unpriced += other.Unpriced
	amount.Incomplete = amount.Incomplete || other.Incomplete
	amount.Overlap = amount.Overlap || other.Overlap
	amount.Retained = amount.Retained || other.Retained
	for _, model := range other.Models {
		amount.addModel(model.Model, model.Amount)
	}
}

type Closed struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Amount
}

type Window struct {
	Pool      string   `json:"pool"`
	Codes     []string `json:"codes"`
	Read      int64    `json:"read"`
	Reset     int64    `json:"reset"`
	Used      *float64 `json:"used"`
	Conflict  bool     `json:"conflict,omitempty"`
	Recovered bool     `json:"recovered,omitempty"`
	Last      int64    `json:"last"`
	AtRead    float64  `json:"atRead"`
	Previous  []Closed `json:"previous,omitempty"`
	// CoverageFrom is the server's authorization start for this reading.
	// It is persisted with the ledger and never accepted from a client.
	CoverageFrom int64 `json:"coverageFrom,omitempty"`
	Amount
}

type Snapshot struct {
	Basis   string   `json:"basis"`
	At      int64    `json:"at"`
	Windows []Window `json:"windows"`
}

type Member struct {
	Name     string   `json:"name"`
	At       int64    `json:"at"`
	Codes    []string `json:"codes"`
	Coverage string   `json:"coverage,omitempty"`
	Reasons  []string `json:"reasons,omitempty"`
	Amount
}

type Pool struct {
	Name         string             `json:"name"`
	Start        int64              `json:"start"`
	Reset        int64              `json:"reset"`
	Read         int64              `json:"read"`
	Used         *float64           `json:"used,omitempty"`
	AtRead       float64            `json:"atRead,omitempty"`
	Estimate     float64            `json:"estimate,omitempty"`
	Reason       string             `json:"reason,omitempty"`
	Coverage     string             `json:"coverage,omitempty"`
	Issues       []string           `json:"issues,omitempty"`
	Members      []Member           `json:"members"`
	Total        Amount             `json:"total"`
	History      []Closed           `json:"history"`
	Audit        *QuotaAudit        `json:"audit,omitempty"`
	Observations []QuotaObservation `json:"observations,omitempty"`
}

type Report struct {
	Basis string `json:"basis"`
	Group string `json:"group"`
	Now   int64  `json:"now"`
	Pools []Pool `json:"pools"`
	Setup string `json:"setup,omitempty"`
}

func decode(data []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(into) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid family data")
	}
	return nil
}

func validHex(value string, size int) bool {
	_, err := hex.DecodeString(value)
	return len(value) == size && err == nil
}

func validPool(name string) bool {
	switch name {
	case "Gemini", "Claude & GPT", "Claude", "GPT":
		return true
	}
	return validHex(name, 16)
}

func validCodes(codes []string) bool {
	seen := map[string]bool{}
	for _, code := range codes {
		if !validHex(code, 16) || seen[code] {
			return false
		}
		seen[code] = true
	}
	return len(codes) <= 64
}

func (amount Amount) valid() bool {
	seen := map[string]bool{}
	for _, model := range amount.Models {
		if model.Model == "" || len(model.Model) > 200 || seen[model.Model] || !model.Amount.valid() {
			return false
		}
		seen[model.Model] = true
	}
	return len(amount.Models) <= 128 &&
		amount.Unpriced >= 0 && amount.Unpriced <= 1e8 && min(amount.Input, amount.Output, amount.Cache) >= 0 && amount.USD() <= 1e8 &&
		(amount.Incomplete || !amount.Overlap && !amount.Retained)
}

func (snap Snapshot) valid() bool {
	if snap.Basis != Basis || snap.At <= 0 || len(snap.Windows) > 32 || snap.Windows == nil {
		return false
	}
	seen := map[string]bool{}
	for _, window := range snap.Windows {
		start := window.Reset - weekMS
		if window.CoverageFrom != 0 || !validPool(window.Pool) || seen[window.Pool] || !validCodes(window.Codes) || len(window.Codes) == 0 ||
			window.Read <= 0 || window.Read > snap.At || window.Read < start || window.Read >= window.Reset ||
			window.Used == nil || !(*window.Used >= 0 && *window.Used <= 100) || !window.Amount.valid() || window.Retained ||
			!(window.AtRead >= 0 && window.AtRead <= window.USD()+1e-7) || window.Last > snap.At || window.Last >= window.Reset ||
			(window.Last != 0 && window.Last < start) || (window.Last == 0 && (window.USD() > 0 || window.Unpriced > 0)) ||
			(window.Last <= window.Read && window.USD()-window.AtRead > 1e-7) || len(window.Previous) > historyLimit {
			return false
		}
		seen[window.Pool] = true
		for _, previous := range window.Previous {
			if previous.Start <= 0 || previous.Start >= previous.End || previous.End > start || previous.End-previous.Start > weekMS || !previous.Amount.valid() || previous.Retained {
				return false
			}
			start = previous.Start
		}
	}
	return true
}
