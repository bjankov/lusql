// Command lusql runs SQL from a file, piped stdin or a terminal:
// `lusql [-data DIR] [-pool PAGES] [-i] [file]`. Without -data the engine
// lives in memory; with it, the data directory DIR is opened (D-23).
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"lusql/internal/cli"
	"lusql/internal/engine"
)

const usage = "usage: lusql [-data DIR] [-pool PAGES] [-i] [file]"

func main() {
	os.Exit(run(os.Args[1:]))
}

// run executes lusql with args and returns the exit code.
func run(args []string) int {
	fs := flag.NewFlagSet("lusql", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	data := fs.String("data", "", "data directory")
	pool := fs.Int("pool", 256, "buffer pool size in pages")
	forceREPL := fs.Bool("i", false, "REPL even when stdin isn't a terminal")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	dataSet, poolSet := false, false
	fs.Visit(func(f *flag.Flag) {
		dataSet = dataSet || f.Name == "data"
		poolSet = poolSet || f.Name == "pool"
	})
	if fs.NArg() > 1 || (poolSet && !dataSet) {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}

	in := os.Stdin
	interactive := *forceREPL
	if fs.NArg() == 1 {
		f, err := os.Open(fs.Arg(0))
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
		interactive = interactive || fi.Mode()&os.ModeCharDevice != 0
	}

	e := engine.New()
	if dataSet {
		var err error
		e, err = engine.Open(*data, engine.Options{PoolFrames: *pool})
		if err != nil {
			fmt.Fprintf(os.Stderr, "lusql: %v\n", err)
			return 1
		}
	}
	code := 0
	if err := cli.Run(e, in, os.Stdout, interactive); err != nil {
		fmt.Fprintf(os.Stderr, "lusql: %v\n", err)
		code = 1
	}
	if e.Stopped() != nil {
		code = 1
	}
	if err := e.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "lusql: %v\n", err)
		code = 1
	}
	return code
}
