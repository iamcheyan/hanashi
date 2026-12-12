package main

import (
	"fmt"
	"runtime"
	"strings"
)

// shellRisk classifies commands before they run in full harness. Simple chains
// and pipelines of known read-only commands are safe; destructive commands,
// shell evaluation, redirects, and commands that cannot be classified require
// approval.
type shellRisk struct {
	Safe   bool
	Reason string
}

func assessShellCommand(command string) shellRisk {
	command = strings.TrimSpace(command)
	if command == "" {
		return shellRisk{Reason: "empty command"}
	}
	if runtime.GOOS == "windows" {
		return shellRisk{Reason: "Windows shell commands always require approval"}
	}
	if strings.ContainsAny(command, "\n\r") {
		return shellRisk{Reason: "multi-line commands require approval"}
	}
	// Command substitution and redirection can hide arbitrary work from a
	// textual scan, so reject them before looking at the first word.
	if strings.Contains(command, "$(") || strings.Contains(command, "`") || strings.ContainsAny(command, "<>") {
		return shellRisk{Reason: "redirection or command substitution requires approval"}
	}
	segments, err := splitReadOnlyShellChain(command)
	if err != nil {
		return shellRisk{Reason: err.Error()}
	}
	for _, segment := range segments {
		fields := shellFields(segment)
		if len(fields) == 0 {
			return shellRisk{Reason: "empty command in shell chain"}
		}
		name := fields[0]
		if strings.Contains(name, "/") || strings.Contains(name, "=") {
			return shellRisk{Reason: "executable paths and assignments require approval"}
		}
		if !safeShellCommands[name] {
			return shellRisk{Reason: fmt.Sprintf("command %q is not on the safe command list", name)}
		}
		var risk shellRisk
		if name == "git" {
			risk = assessGitCommand(fields[1:])
		} else {
			risk = assessCommandOptions(name, fields[1:])
		}
		if !risk.Safe {
			return risk
		}
	}
	return shellRisk{Safe: true}
}

// splitReadOnlyShellChain separates literal shell lists and pipelines while
// respecting quotes. Background jobs, grouping, redirects, and evaluation are
// deliberately left for a human to approve.
func splitReadOnlyShellChain(command string) ([]string, error) {
	var segments []string
	var part strings.Builder
	var quote rune
	flush := func() error {
		value := strings.TrimSpace(part.String())
		part.Reset()
		if value == "" {
			return fmt.Errorf("empty command in shell chain")
		}
		segments = append(segments, value)
		return nil
	}
	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if quote != 0 {
			part.WriteRune(r)
			if r == quote {
				quote = 0
			}
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
			part.WriteRune(r)
		case '\\':
			return nil, fmt.Errorf("escaped shell syntax requires approval")
		case '`':
			return nil, fmt.Errorf("command substitution requires approval")
		case '$':
			if i+1 < len(runes) && runes[i+1] == '(' {
				return nil, fmt.Errorf("command substitution requires approval")
			}
			part.WriteRune(r)
		case '<', '>':
			return nil, fmt.Errorf("redirection requires approval")
		case '(', ')', '{', '}':
			return nil, fmt.Errorf("shell grouping and control structures require approval")
		case '&':
			if i+1 < len(runes) && runes[i+1] == '&' {
				i++
				if err := flush(); err != nil {
					return nil, err
				}
				continue
			}
			return nil, fmt.Errorf("background commands require approval")
		case '|':
			if i+1 < len(runes) && runes[i+1] == '|' {
				i++
			}
			if err := flush(); err != nil {
				return nil, err
			}
		case ';':
			if err := flush(); err != nil {
				return nil, err
			}
		default:
			part.WriteRune(r)
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote requires approval")
	}
	if strings.TrimSpace(part.String()) != "" {
		if err := flush(); err != nil {
			return nil, err
		}
	} else if len(segments) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	return segments, nil
}

// assessCommandOptions rejects options that turn a read-only command into a
// writer or an arbitrary-code runner.
func assessCommandOptions(name string, args []string) shellRisk {
	if name == "env" {
		for i := 0; i < len(args); i++ {
			arg := args[i]
			switch {
			case arg == "-i" || arg == "--ignore-environment":
				continue
			case arg == "-u" || arg == "--unset":
				i++
				if i >= len(args) {
					return shellRisk{Reason: "env unset option is incomplete"}
				}
			case strings.HasPrefix(arg, "--unset=") || strings.Contains(arg, "=") && !strings.HasPrefix(arg, "-"):
				continue
			case strings.HasPrefix(arg, "-"):
				return shellRisk{Reason: "env option may change command parsing"}
			default:
				if !safeShellCommands[arg] {
					return shellRisk{Reason: fmt.Sprintf("env command %q is not on the safe command list", arg)}
				}
				return assessCommandOptions(arg, args[i+1:])
			}
		}
		return shellRisk{Reason: "env requires an explicit safe command"}
	}
	if name == "go" {
		if len(args) > 0 {
			switch args[0] {
			case "test", "build", "vet", "fmt", "list", "version", "env", "doc", "help":
				return shellRisk{Safe: true}
			}
		}
		return shellRisk{Reason: "this go subcommand can execute code or modify files outside the workspace"}
	}
	for _, arg := range args {
		switch name {
		case "sed":
			if arg == "-i" || strings.HasPrefix(arg, "-i") || strings.HasPrefix(arg, "--in-place") {
				return shellRisk{Reason: "sed in-place editing requires approval"}
			}
			if arg == "-f" || strings.HasPrefix(arg, "--file") {
				return shellRisk{Reason: "sed scripts from files require approval"}
			}
		case "sort":
			if arg == "-o" || strings.HasPrefix(arg, "--output") {
				return shellRisk{Reason: "sort output files require approval"}
			}
		case "grep", "rg":
			if arg == "--pre" || strings.HasPrefix(arg, "--pre=") {
				return shellRisk{Reason: "grep preprocessor commands require approval"}
			}
		case "find":
			for _, action := range []string{"-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint"} {
				if arg == action {
					return shellRisk{Reason: "find actions requiring approval"}
				}
			}
		case "env":
			if arg == "-S" || strings.HasPrefix(arg, "--split-string") {
				return shellRisk{Reason: "env split-string execution requires approval"}
			}
		}
	}
	return shellRisk{Safe: true}
}

// shellFields splits literal words while keeping quoted text together. An
// unterminated quote is not safe to guess, so it returns nil.
func shellFields(command string) []string {
	var fields []string
	var word strings.Builder
	quoted, started := rune(0), false
	for _, r := range command {
		switch {
		case quoted != 0:
			if r == quoted {
				quoted, started = 0, true
				continue
			}
			word.WriteRune(r)
		case r == '\'' || r == '"':
			quoted, started = r, true
		case r == '\\':
			return nil
		case r == ' ' || r == '\t':
			if started {
				fields = append(fields, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteRune(r)
			started = true
		}
	}
	if quoted != 0 {
		return nil
	}
	if started {
		fields = append(fields, word.String())
	}
	return fields
}

// assessGitCommand keeps only non-mutating, local inspection subcommands.
func assessGitCommand(args []string) shellRisk {
	// Match the subcommand directly. Scanning every argument would let a
	// read-only subcommand plus a path named like a write subcommand pass.
	for {
		if len(args) == 0 {
			return shellRisk{Reason: "bare git requires approval"}
		}
		if !strings.HasPrefix(args[0], "-") {
			break
		}
		// Global options that change the repository, config, or executed programs
		// are unsafe, including their --name=value forms.
		for _, option := range []string{"-C", "--git-dir", "--work-tree", "--exec-path", "--config-env", "-c"} {
			if args[0] == option || strings.HasPrefix(args[0], option+"=") {
				return shellRisk{Reason: "git options changing repository or config require approval"}
			}
		}
		// Subcommand options that can execute another program.
		for _, option := range []string{"--exec", "--upload-pack", "--receive-pack", "--open-files-in-pager"} {
			if strings.HasPrefix(option, "--") && strings.HasPrefix(args[0], option) {
				return shellRisk{Reason: "git option can execute programs"}
			}
		}
		args = args[1:]
	}
	switch args[0] {
	case "branch", "tag":
		if len(args) == 1 || len(args) == 2 && (args[1] == "--list" || args[1] == "-l") {
			return shellRisk{Safe: true}
		}
	case "status", "log", "diff", "show", "rev-parse", "ls-files",
		"blame", "describe", "shortlog", "grep":
		// Inspect subcommand options after the subcommand too.
		for _, arg := range args[1:] {
			for _, option := range []string{"--exec", "--upload-pack", "--receive-pack", "--open-files-in-pager"} {
				if strings.HasPrefix(arg, option) {
					return shellRisk{Reason: "git option can execute programs"}
				}
			}
		}
		return shellRisk{Safe: true}
	}
	return shellRisk{Reason: fmt.Sprintf("git %q is not on the read-only allowlist", args[0])}
}

// safeShellCommands are commands whose direct effects are limited to local
// inspection or ordinary project checks. Mutating, remote, or executable-code
// commands stay outside this list unless a dedicated subcommand rule permits them.
var safeShellCommands = map[string]bool{
	"basename": true, "cat": true, "cd": true, "cut": true, "date": true, "df": true,
	"diff": true, "dirname": true, "du": true, "echo": true, "env": true,
	"false": true, "file": true, "find": true, "git": true, "grep": true, "head": true,
	"id": true, "ls": true, "printf": true, "pwd": true, "readlink": true,
	"realpath": true, "rg": true, "sed": true, "seq": true, "sort": true, "go": true,
	"stat": true, "tail": true, "test": true, "tr": true, "true": true,
	"uname": true, "uniq": true, "wc": true, "which": true, "whoami": true,
}
