package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/egoist/mygo/ui"

	"capy/internal/protocol"
)

const appVersion = "0.1.0-dev"

type shellApp struct {
	version string
}

func (a *shellApp) view(c *ui.Context) {
	t := c.Theme()
	if c.Vibrancy() {
		c.Root().Background(ui.Transparent)
	}
	bar := c.TitleBar()
	ui.Column(c).Fill().Children(func() {
		ui.Row(c).
			Height(max(bar.Height, 40)).
			Padding(0, bar.Right+12, 0, bar.Left+12).
			AlignItems(ui.Center).
			Gap(8).
			DragWindow().
			Children(func() {
				ui.Text(c, "Capy").FontSize(13).Bold()
				ui.Spacer(c)
				ui.Text(c, a.version).FontSize(12).TextColor(t.TextMuted)
			})
		ui.Divider(c)
		ui.Column(c).Grow(1).Center().Gap(12).Padding(24).Children(func() {
			ui.Text(c, "Capy Local").FontSize(24).Bold()
			ui.Text(c, "Native Go + MyGo v0.10.0 workspace scaffold ready.").TextColor(t.TextMuted)
		})
	})
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "daemon":
			if err := runDaemonCLI(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "capy daemon: %v\n", err)
				os.Exit(1)
			}
			return
		case "status":
			runStatusCLI()
			return
		case "version", "--version", "-v":
			fmt.Printf("capy %s (protocol v%d)\n", appVersion, protocol.ProtocolVersion)
			return
		}
	}

	a := &shellApp{version: appVersion}
	mygo.App.WhenReady(func() {
		mygo.NewWindow(mygo.WindowOptions{
			Title:                "Capy",
			Width:                1440,
			Height:               900,
			MinWidth:             900,
			MinHeight:            600,
			StateKey:             "main",
			TitleBarStyle:        mygo.TitleBarHiddenInset,
			TrafficLightPosition: &mygo.Point{X: 14, Y: 14},
			TitleBarHeight:       40,
			Vibrancy:             mygo.VibrancySidebar,
			Content:              ui.View(a.view),
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func runDaemonCLI(args []string) error {
	// Verify SQLite availability for standalone daemon invocation (`capy daemon --check-sqlite <path>`).
	if len(args) >= 2 && args[0] == "--check-sqlite" {
		return checkSQLite(args[1])
	}
	fmt.Printf("capyd %s (protocol v%d): daemon runtime pending Stage 2 wiring\n", appVersion, protocol.ProtocolVersion)
	return nil
}

func runStatusCLI() {
	status := protocol.HealthStatus{
		Ready:           false,
		Version:         appVersion,
		ProtocolVersion: protocol.ProtocolVersion,
		PID:             os.Getpid(),
		CheckedAt:       time.Now().UTC(),
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(status)
}

func checkSQLite(dbPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return err
	}
	db, err := sqlite.Open(ctx, dbPath, sqlite.OpenOptions{BusyTimeout: 5 * time.Second})
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.Query(ctx, "PRAGMA journal_mode = WAL")
	if err != nil {
		return err
	}
	if len(rows.Values) != 1 || len(rows.Values[0]) != 1 || rows.Values[0][0] != "wal" {
		return fmt.Errorf("unexpected journal_mode: %+v", rows.Values)
	}
	if _, err := db.Execute(ctx, "CREATE TABLE IF NOT EXISTS _capy_check (id INTEGER PRIMARY KEY, val TEXT)"); err != nil {
		return err
	}
	if _, err := db.Execute(ctx, "INSERT OR REPLACE INTO _capy_check (id, val) VALUES (1, 'ok')"); err != nil {
		return err
	}
	got, err := db.Query(ctx, "SELECT val FROM _capy_check WHERE id = 1")
	if err != nil {
		return err
	}
	if len(got.Values) != 1 || got.Values[0][0] != "ok" {
		return fmt.Errorf("unexpected query result: %+v", got.Values)
	}
	fmt.Printf("sqlite ok (WAL verified at %s)\n", dbPath)
	return nil
}
