package plugin

import (
	"bufio"
	"context"
	"io"
	"os"

	"golang.org/x/term"
)

// An interactive console redraws the prompt and any partially typed command
// after background messages. Redirected input keeps the plain scanner.
type mcpPrompt struct {
	out      io.Writer
	terminal *term.Terminal
	restore  func()
}

func newMCPPrompt() mcpPrompt {
	plain := mcpPrompt{out: os.Stderr, restore: func() {}}
	input, output := int(os.Stdin.Fd()), int(os.Stderr.Fd())
	if !term.IsTerminal(input) || !term.IsTerminal(output) || os.Getenv("TERM") == "dumb" {
		return plain
	}
	restoreOutput, err := enableMCPPromptOutput(os.Stderr.Fd())
	if err != nil {
		return plain
	}
	state, err := term.MakeRaw(input)
	if err != nil {
		restoreOutput()
		return plain
	}
	width, height, err := term.GetSize(output)
	prompt := "[y/n] Decide  [l] Pending  [a] Clients  [config] Settings  [logs] Traffic  [h] Help  MCP > "
	if err != nil || width < len(prompt) {
		prompt = "[l] [a] [logs] [h] MCP > "
	}
	console := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{os.Stdin, os.Stderr}, prompt)
	if err == nil && width > 0 && height > 0 {
		_ = console.SetSize(width, height)
	}
	return mcpPrompt{out: console, terminal: console, restore: func() {
		_ = term.Restore(input, state)
		restoreOutput()
	}}
}

func (p mcpPrompt) readCommands(ctx context.Context, stop context.CancelFunc, execute func(string)) {
	if p.terminal == nil {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() && ctx.Err() == nil {
			execute(scanner.Text())
		}
		return
	}
	for ctx.Err() == nil {
		line, err := p.terminal.ReadLine()
		if err != nil {
			stop()
			return
		}
		if ctx.Err() == nil {
			execute(line)
		}
	}
}
