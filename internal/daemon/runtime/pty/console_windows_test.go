package pty

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Run inside the real ConPTY so tests do not require Unix tools or PowerShell.
func TestConsoleHelper(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-2] != "--" {
		return
	}
	switch args[len(args)-1] {
	case "sleep":
		time.Sleep(15 * time.Millisecond)
	case "burst":
		time.Sleep(50 * time.Millisecond)
		for i := 0; i < 500; i++ {
			fmt.Printf("LINE_%04d_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789\r\n", i)
		}
		fmt.Print("FINAL_MARKER_END\r\n")
	case "cat", "interactive":
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			if scanner.Text() == "size" {
				var info windows.ConsoleScreenBufferInfo
				if err := windows.GetConsoleScreenBufferInfo(windows.Stdout, &info); err != nil {
					t.Fatal(err)
				}
				fmt.Printf("MARKER_%s %d %d\r\n", os.Getenv("NOVA_TAG"), info.Size.Y, info.Size.X)
			} else {
				fmt.Println(scanner.Text())
			}
		}
	}
}

func TestWindowsDefaultShell(t *testing.T) {
	t.Setenv("SHELL", "")
	shell, args := resolveShell("", []string{"/d", "/c", "echo %NOVA_TEST_VALUE%"})
	cmd := exec.Command(shell, args...)
	cmd.Dir = t.TempDir()
	cmd.Env = BuildCleanEnv(os.Environ(), map[string]string{"NOVA_TEST_VALUE": "native-shell-ok"})
	term, err := startTerminal(cmd, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	timer := time.AfterFunc(5*time.Second, func() { _ = term.kill() })
	defer timer.Stop()
	output, err := io.ReadAll(term)
	if err != nil {
		t.Fatal(err)
	}
	if err := term.wait(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), "native-shell-ok") {
		t.Fatalf("unexpected shell output: %q", output)
	}
}
