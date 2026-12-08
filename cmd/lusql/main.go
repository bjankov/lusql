// Command lusql runs SQL from a file, piped stdin or a terminal:
// `lusql [file]`.
package main

import (
	"fmt"
	"os"

	"lusql/internal/cli"
	"lusql/internal/engine"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// run executes lusql with args and returns the exit code.
func run(args []string) int {
	if len(args) > 1 {
		fmt.Fprintln(os.Stderr, "usage: lusql [file]")
		return 2
	}
	in := os.Stdin
	interactive := false
	if len(args) == 1 {
		f, err := os.Open(args[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "lusql: %v\n", err)
			return 1
		}
		defer f.Close()
		in = f
	} else {
		fi, err := os.Stdin.Stat()
		if err != nil {
			fmt.Fprintf(os.Stderr, "lusql: %v\n", err)
			return 1
		}
		interactive = fi.Mode()&os.ModeCharDevice != 0
	}
	if err := cli.Run(engine.New(), in, os.Stdout, interactive); err != nil {
		fmt.Fprintf(os.Stderr, "lusql: %v\n", err)
		return 1
	}
	return 0
}
