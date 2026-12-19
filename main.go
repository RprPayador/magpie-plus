// magpie — one place to pick every agent's model. The commands live in
// internal/cli; this is only where the binary starts.
package main

import (
	_ "embed"
	"strconv"

	"github.com/yetone/magpie/internal/cli"
	"github.com/yetone/magpie/internal/notices"
	"github.com/yetone/magpie/internal/update"
	// the built-in plugins, registered with the runtime (internal/pluginrt)
	_ "github.com/yetone/magpie/plugins/all"
)

// version is set at build time: -ldflags "-X main.version=…" (Makefile,
// Dockerfile, magpie-releases), so it stays in package main.
var version = "dev"

// pinned marks a customized build that must not follow upstream releases,
// such as the family client: -ldflags "-X main.pinned=true". See
// update.Pinned.
var pinned = "true"

// the notices of what is compiled into every build (moejs's Intl data and
// code), carried by the binary itself, since most release assets are a
// bare binary
//
//go:embed THIRD_PARTY_NOTICES
var thirdParty string

func main() {
	notices.Text = thirdParty
	update.Pinned, _ = strconv.ParseBool(pinned)
	cli.Main(version)
}
