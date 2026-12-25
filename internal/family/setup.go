package family

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/yetone/magpie/internal/steady"
)

func Initialize(dir, address, name string, members []string) error {
	base, err := serverBase(address)
	if err != nil || !validName(name) || len(members) == 0 || len(members) > 64 {
		return ErrDenied
	}
	view := randomKey()
	current := group{Name: name, Viewers: []string{digest(view)}}
	seen := map[string]bool{}
	for _, member := range members {
		if !validName(member) || seen[member] {
			return ErrDenied
		}
		seen[member] = true
		current.Members = append(current.Members, memberSpec{Name: member})
	}
	config, err := json.MarshalIndent([]group{current}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err := steady.WriteFile(filepath.Join(dir, "groups.json"), config, 0600); err != nil {
		return err
	}
	return (Client{base: base, view: view}).save(filepath.Join(dir, "viewer.json"))
}
