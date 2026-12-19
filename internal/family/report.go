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
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	Cache      float64 `json:"cache"`
	Unpriced   int     `json:"unpriced"`
	Incomplete bool    `json:"incomplete,omitempty"`
	Overlap    bool    `json:"overlap,omitempty"`
	Retained   bool    `json:"retained,omitempty"`
}

func (amount Amount) USD() float64 { return amount.Input + amount.Output + amount.Cache }

func (amount *Amount) add(other Amount) {
	amount.Input += other.Input
	amount.Output += other.Output
	amount.Cache += other.Cache
	amount.Unpriced += other.Unpriced
	amount.Incomplete = amount.Incomplete || other.Incomplete
	amount.Overlap = amount.Overlap || other.Overlap
	amount.Retained = amount.Retained || other.Retained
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
	Amount
}

type Snapshot struct {
	Basis   string   `json:"basis"`
	At      int64    `json:"at"`
	Windows []Window `json:"windows"`
}

type Member struct {
	Name  string   `json:"name"`
	At    int64    `json:"at"`
	Codes []string `json:"codes"`
	Amount
}

type Pool struct {
	Name     string   `json:"name"`
	Start    int64    `json:"start"`
	Reset    int64    `json:"reset"`
	Read     int64    `json:"read"`
	Used     *float64 `json:"used,omitempty"`
	AtRead   float64  `json:"atRead,omitempty"`
	Estimate float64  `json:"estimate,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Members  []Member `json:"members"`
	Total    Amount   `json:"total"`
	History  []Closed `json:"history"`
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
	return amount.Unpriced >= 0 && amount.Unpriced <= 1e8 && min(amount.Input, amount.Output, amount.Cache) >= 0 && amount.USD() <= 1e8 &&
		(amount.Incomplete || !amount.Overlap && !amount.Retained)
}

func (snap Snapshot) valid() bool {
	if snap.Basis != Basis || snap.At <= 0 || len(snap.Windows) > 32 || snap.Windows == nil {
		return false
	}
	seen := map[string]bool{}
	for _, window := range snap.Windows {
		start := window.Reset - weekMS
		if !validPool(window.Pool) || seen[window.Pool] || !validCodes(window.Codes) || len(window.Codes) == 0 ||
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
