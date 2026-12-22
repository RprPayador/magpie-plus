package main

import (
	"bufio"
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yetone/magpie/internal/family"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "serve" {
		handler, err := family.NewManaged(os.Args[2])
		if err != nil {
			log.Fatal("cannot open managed family directory")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		handler.StartAutoRefresh(ctx)
		listen(ctx, handler)
		waitCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = handler.WaitAutoRefreshStopped(waitCtx)
		cancel()
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "init" {
		if len(os.Args) < 6 {
			log.Fatal("usage: family-usage init <new-directory> <server-url> <group> <member> [member...]")
		}
		if err := family.Initialize(os.Args[2], os.Args[3], os.Args[4], os.Args[5:]); err != nil {
			log.Fatal("initialization failed: check new directory, server URL and unique names")
		}
		log.Print("created groups.json and private viewer.json; keep viewer.json on the administrator's device")
		return
	}
	if len(os.Args) != 3 && len(os.Args) != 6 && len(os.Args) != 7 {
		log.Fatal("usage: family-usage <groups.json> <storage directory> [invite|invite-ledger-only|revoke group member [private-output-file]]")
	}
	config, err := os.ReadFile(os.Args[1])
	if err != nil {
		log.Fatal("cannot read groups")
	}
	handler, err := family.NewServer(config, os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	if len(os.Args) > 3 {
		action, group, member := os.Args[3], os.Args[4], os.Args[5]
		if action == "revoke" && len(os.Args) == 6 {
			if handler.Revoke(group, member) != nil {
				log.Fatal("revocation failed")
			}
			return
		}
		if len(os.Args) != 7 || action != "invite" && action != "invite-ledger-only" {
			log.Fatal("invalid command")
		}
		input := bufio.NewScanner(os.Stdin)
		if !input.Scan() {
			log.Fatal("provide the manually verified AGY address on stdin")
		}
		file, err := os.OpenFile(os.Args[6], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			log.Fatal("choose a new private output file")
		}
		code, err := handler.Invite(group, member, input.Text(), action == "invite-ledger-only")
		if err == nil {
			_, err = file.WriteString(code)
		}
		if file.Close() != nil || err != nil {
			log.Fatal("invitation failed, revoke before retry")
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listen(ctx, handler)
}

func listen(ctx context.Context, handler http.Handler) {
	server := http.Server{
		Addr: "127.0.0.1:3496", Handler: handler,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
