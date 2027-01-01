package main

import (
	"fmt"
	"net/url"
	"strings"
)

// Only the official Unix script has a known argument grammar. Arbitrary
// scripts and PowerShell keep their original argv unless explicitly opted in.
func officialUnixScript(script string) bool {
	u, err := url.Parse(script)
	return err == nil && u.Scheme == "https" && u.Host == "raw.githubusercontent.com" &&
		strings.HasPrefix(u.Path, "/yogasw/wick/") &&
		strings.HasSuffix(u.Path, "/scripts/deploy-from-source.sh")
}

type deployArg struct {
	key    string
	tokens []string
	repeat bool
}

func parseDeployArgs(args []string) ([]deployArg, error) {
	var parsed []deployArg
	for i := 0; i < len(args); i++ {
		flag := args[i]
		switch flag {
		case "--ref", "--src", "--dir", "--git", "--branch", "--app", "--wick", "--swap-mib", "--before-build", "--after-build":
			if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
				return nil, fmt.Errorf("missing value for %s", flag)
			}
			parsed = append(parsed, deployArg{flag, args[i:i+2], flag == "--before-build" || flag == "--after-build"})
			i++
		case "--restart", "--no-install", "--force", "--force-fe", "--force-fe-deps", "--no-upgrade", "--no-pull", "--no-bump", "--no-test", "--all-plugins", "--bump-plugins", "--dry-run", "--low-resource", "--clean-caches-before", "--clean-caches", "--help", "-h":
			parsed = append(parsed, deployArg{flag, args[i:i+1], false})
		default:
			if strings.HasPrefix(flag, "-") {
				return nil, fmt.Errorf("unrecognized Wick deploy flag; use args_mode=append or replace")
			}
			// Positional command/plugin keys retain their order.
			parsed = append(parsed, deployArg{tokens: args[i:i+1]})
		}
	}
	return parsed, nil
}

// resolveDeployArgs never modifies the stored profile. Extra singular flags
// win; an extra repeatable hook replaces that hook phase's saved list, while
// distinct hooks within the selected list retain their order.
func resolveDeployArgs(script, mode string, saved, extra []string) ([]string, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	appendArgs := func() []string { return append(append([]string{}, saved...), extra...) }
	switch mode {
	case "", "auto":
		if !officialUnixScript(script) {
			return appendArgs(), nil
		}
	case "append":
		return appendArgs(), nil
	case "replace":
		return append([]string{}, extra...), nil
	case "merge":
	default:
		return nil, fmt.Errorf("args_mode must be auto, merge, append or replace")
	}
	base, err := parseDeployArgs(saved)
	if err != nil {
		return nil, err
	}
	overrides, err := parseDeployArgs(extra)
	if err != nil {
		return nil, err
	}
	replaced := map[string]bool{}
	for _, arg := range overrides {
		if arg.key != "" {
			replaced[arg.key] = true
		}
	}
	var combined []deployArg
	for _, arg := range base {
		if !replaced[arg.key] {
			combined = append(combined, arg)
		}
	}
	combined = append(combined, overrides...)
	last := map[string]int{}
	for i, arg := range combined {
		if arg.key != "" && !arg.repeat {
			last[arg.key] = i
		}
	}
	var result []string
	seenHooks := map[[2]string]bool{}
	for i, arg := range combined {
		if arg.repeat {
			pair := [2]string{arg.key, arg.tokens[1]}
			if seenHooks[pair] {
				continue
			}
			seenHooks[pair] = true
		} else if arg.key != "" && last[arg.key] != i {
			continue
		}
		result = append(result, arg.tokens...)
	}
	return result, nil
}
