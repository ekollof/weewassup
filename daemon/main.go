package main

import (
	"database/sql"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	sqlite "modernc.org/sqlite"
)

var version = "0.1.0"

func init() {
	// whatsmeow's sqlstore asks for the "sqlite3" driver name.
	sql.Register("sqlite3", &sqlite.Driver{})
}

func main() {
	var (
		socket          = flag.String("socket", "", "unix socket path")
		stateDir        = flag.String("state-dir", "", "state directory")
		logPath         = flag.String("log", "", "log file")
		mock            = flag.Bool("mock", false, "serve fake chats without connecting to WhatsApp")
		noMedia         = flag.Bool("no-media", false, "do not download incoming media")
		debug           = flag.Bool("debug", false, "verbose logging")
		showVer         = flag.Bool("version", false, "print version")
		presenceAuto    = flag.Int("presence-auto-subscribe", -1, "recent DMs to auto-subscribe for presence (0 disables, -1 = default 15)")
		mediaMaxAgeDays = flag.Int("media-max-age-days", 0, "delete downloaded media older than this many days (0 = keep)")
		mediaMaxSizeMiB = flag.Int64("media-max-size-mib", 0, "total downloaded media cap in MiB, oldest first (0 = unlimited)")
	)
	flag.Parse()

	if *showVer {
		fmt.Println("weewassupd", version)
		return
	}

	dir := *stateDir
	if dir == "" {
		dir = defaultStateDir()
	}
	sock := *socket
	if sock == "" {
		sock = defaultSocketPath(dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "weewassupd: create state dir: %v\n", err)
		os.Exit(1)
	}

	if *logPath != "" {
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "weewassupd: open log: %v\n", err)
			os.Exit(1)
		}
		defer f.Close()
		log.SetOutput(f)
	} else {
		log.SetOutput(os.Stderr)
	}
	if *debug {
		log.SetFlags(log.LstdFlags | log.Lmicroseconds | log.Lshortfile)
	}
	log.Printf("weewassupd %s starting (state=%s socket=%s mock=%v)", version, dir, sock, *mock)

	app, err := NewApp(sock, dir, *mock)
	if err != nil {
		log.Fatalf("init: %v", err)
	}
	app.mediaEnabled = !*noMedia
	if *presenceAuto >= 0 {
		app.presenceAuto = *presenceAuto
	}
	app.mediaMaxAgeDays = *mediaMaxAgeDays
	app.mediaMaxSizeMiB = *mediaMaxSizeMiB

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		app.Shutdown()
	}()

	if err := app.Serve(); err != nil {
		log.Printf("serve: %v", err)
		app.Shutdown()
		os.Exit(1)
	}
	app.Shutdown()
}
