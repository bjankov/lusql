package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"lusql/internal/engine"
	"lusql/internal/tokenizer"
)

const (
	promptFirst = "lusql> "
	promptMore  = "   ...> "
)

// Run reads SQL from in, executes it on e and writes the Format output of
// every Result to out. In script mode (interactive == false) it executes all
// of in at once; as a REPL it prompts before each line and executes its
// buffer each time the buffer's last token is `;`, returning after the line
// that runs `.exit;` or stops the engine (D-29). SQL errors are output;
// Run returns an error only when reading in, writing out or Format fails.
func Run(e *engine.Engine, in io.Reader, out io.Writer, interactive bool) error {
	if interactive {
		return runREPL(e, in, out)
	}
	sql, err := io.ReadAll(in)
	if err != nil {
		return fmt.Errorf("read input: %w", err)
	}
	_, err = execute(e, string(sql), out)
	return err
}

// runREPL is Run's interactive mode.
func runREPL(e *engine.Engine, in io.Reader, out io.Writer) error {
	r := bufio.NewReader(in)
	var buf strings.Builder
	for {
		p := promptFirst
		if buf.Len() > 0 {
			p = promptMore
		}
		if _, err := io.WriteString(out, p); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
		line, err := r.ReadString('\n')
		atEOF := errors.Is(err, io.EOF)
		if err != nil && !atEOF {
			return fmt.Errorf("read input: %w", err)
		}
		if line != "" {
			buf.WriteString(strings.TrimSuffix(line, "\n"))
			buf.WriteString("\n")
			toks := tokenizer.Tokenize(buf.String())
			switch {
			case len(toks) == 1:
				// Only the EOF token: whitespace or comments.
				buf.Reset()
			case toks[len(toks)-2].Text == ";":
				exit, err := execute(e, buf.String(), out)
				buf.Reset()
				if err != nil || exit || e.Stopped() != nil {
					return err
				}
			}
		}
		if atEOF {
			break
		}
	}
	if buf.Len() > 0 {
		_, err := execute(e, buf.String(), out)
		return err
	}
	return nil
}

// execute runs sql on e, writes each Result's Format output to out and
// reports whether the last Result was `.exit;`.
func execute(e *engine.Engine, sql string, out io.Writer) (bool, error) {
	exit := false
	for _, res := range e.Execute(sql) {
		s, err := Format(res)
		if err != nil {
			return false, err
		}
		if _, err := io.WriteString(out, s); err != nil {
			return false, fmt.Errorf("write output: %w", err)
		}
		exit = res.Tag == engine.TagExit
	}
	return exit, nil
}
