// Package sessions is the Sessions page: the agents' past conversations,
// to read, search, resume and export. Off, the page leaves the window;
// the gateway still records conversations while Settings asks it to, and
// that keeps the plugin on.
package sessions

import (
	"github.com/yetone/magpie/internal/pluginrt"
	"github.com/yetone/magpie/internal/settings"
)

type Settings struct {
	PreferredWorkspaces string `json:"preferredWorkspaces" title:"Preferred workspaces" description:"Workspace paths in preference order, one per line. Use the first path recorded by the session; otherwise keep its original folder." multiline:"true"`
}

func init() {
	pluginrt.Register(pluginrt.Manifest{
		ID: "sessions", API: "^1", Requires: []string{"window"},
		Name: "Sessions", Sub: "Your agents' past conversations: read, search, resume and export them",
		One: "Recording gateway conversations", Many: "Recording gateway conversations",
		InUse: func() (int, error) {
			s, err := settings.LoadChecked()
			if err != nil {
				return 0, err
			}
			if s.GatewayConversations {
				return 1, nil
			}
			return 0, nil
		},
		Settings: Settings{},
		Parts:    []pluginrt.Part{{Slot: "nav.page", Key: "sessions"}},
		Client:   []string{"i18n.js", "sessions.css", "client.js"},
	})
}
