package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/safeexec"
)

const cliOutputLimit = 128 << 10

type cliInput struct {
	ArgsJSON string `wick:"required;textarea;desc=JSON array of exact arguments after the obsidian executable, with one string per argument."`
}

type folderInput struct {
	Path string `wick:"required;desc=Relative folder path in the native Obsidian vault."`
}

func folderCreate(c *connector.Ctx) (any, error) {
	args, err := folderArgs(c.Input("path"), strings.TrimSpace(c.Cfg("cli_vault")))
	if err != nil {
		return nil, err
	}
	return callCLI(c.Context(), args)
}

func folderArgs(path, vault string) ([]string, error) {
	if len(path) > 1024 || !validNotePath(path) {
		return nil, errors.New("provide a visible folder path relative to the vault")
	}
	// JSON quoting keeps the vault path literal in the fixed Vault API call.
	literal, err := json.Marshal(path)
	if err != nil {
		return nil, err
	}
	args := []string{"eval", "code=app.vault.createFolder(" + string(literal) + ").then(folder => folder.path)"}
	if vault == "" {
		return args, nil
	}
	return append([]string{"vault=" + vault}, args...), nil
}

type cliResult struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
}

func cliHelp(c *connector.Ctx) (any, error) {
	return callCLI(c.Context(), []string{"help"})
}

func cliRun(c *connector.Ctx) (any, error) {
	args, err := nativeArgs(c.Input("args_json"), strings.TrimSpace(c.Cfg("cli_vault")))
	if err != nil {
		return nil, err
	}
	return callCLI(c.Context(), args)
}

func nativeArgs(raw, vault string) ([]string, error) {
	var args []string
	if len(raw) > 64<<10 || json.Unmarshal([]byte(raw), &args) != nil || len(args) < 1 || len(args) > 128 {
		return nil, errors.New("args_json must be a JSON array of 1–128 argument strings, up to 64 KiB")
	}
	if strings.TrimSpace(args[0]) == "" {
		return nil, errors.New("the native command cannot be blank")
	}
	for _, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return nil, errors.New("native arguments cannot contain NUL")
		}
	}
	if vault != "" && !strings.HasPrefix(args[0], "vault=") {
		args = append([]string{"vault=" + vault}, args...)
	}
	return args, nil
}

func callCLI(ctx context.Context, args []string) (cliResult, error) {
	bin, err := safeexec.LookPath("obsidian")
	if err != nil {
		// The Linux registration flow copies the CLI here, even when the
		// Wick service's PATH omits the desktop user's local bin directory.
		if home, homeErr := os.UserHomeDir(); homeErr == nil {
			bin, err = safeexec.LookPath(filepath.Join(home, ".local", "bin", "obsidian"))
		}
	}
	if err != nil {
		return cliResult{}, errors.New("Obsidian CLI is unavailable for the Wick user. Enable and register the CLI in the running desktop app")
	}
	return executeCLI(ctx, bin, args)
}

func executeCLI(ctx context.Context, bin string, args []string) (cliResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	// Invoke the registered CLI with literal argv. Shell syntax stays data.
	cmd := safeexec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr cliBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	out := cliResult{
		Stdout: stdout.String(), Stderr: stderr.String(),
		Truncated: stdout.truncated || stderr.truncated,
	}
	if err != nil && ctx.Err() != nil {
		return cliResult{}, errors.New("Obsidian CLI timed out or was canceled")
	}
	if cmd.ProcessState != nil && !cmd.ProcessState.Success() {
		out.ExitCode = cmd.ProcessState.ExitCode()
		return out, nil
	}
	if err != nil {
		return cliResult{}, errors.New("cannot run the Obsidian CLI")
	}
	return out, nil
}

type cliBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *cliBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), cliOutputLimit-b.buf.Len())
	b.truncated = b.truncated || keep < len(p)
	_, _ = b.buf.Write(p[:keep])
	return len(p), nil
}

func (b *cliBuffer) String() string {
	if utf8.Valid(b.buf.Bytes()) {
		return b.buf.String()
	}
	return strings.ToValidUTF8(b.buf.String(), "�")
}
