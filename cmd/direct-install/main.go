package main

import (
	"fmt"
	"os"

	"github.com/yetone/magpie/internal/update"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "Usage: direct-install <staged-binary> <installed-binary>")
		os.Exit(2)
	}
	if err := update.InstallBinary(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
