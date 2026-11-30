//go:build !android && !ios

package main

import (
	"errors"
	"fmt"
	"os"
)

func main() {
	handled, err := dispatchCLI(os.Args[1:], os.Stdout, os.Stderr)
	if handled {
		if err != nil {
			var exitErr *cliExitError
			if errors.As(err, &exitErr) {
				if exitErr.err != nil {
					fmt.Fprintf(os.Stderr, "nova: %v\n", exitErr.err)
				}
				os.Exit(exitErr.code)
			}
			fmt.Fprintf(os.Stderr, "nova: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := runGUI(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "nova: %v\n", err)
		os.Exit(1)
	}
}
