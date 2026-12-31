package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ginkida/gokin-studio/internal/engine/wsl"
)

// repositoryProgramKeys matches the settings that name a program Git (or
// git-lfs, which Git starts as a filter) runs. A repository's own .git/config
// can set every one of them.
const repositoryProgramKeys = `^(filter|merge|gpg|credential|lfs|hook)\.|^core\.(sshcommand|askpass)$`

// SafeArgs returns args preceded by the options that keep Git from running
// programs named by the repository's own configuration: hooks, fsmonitor, diff,
// merge and filter drivers, signing programs, and the transport commands of a
// lazy fetch from a promisor remote. A .git directory can come from an unpacked
// archive or be written by a sandboxed command, while these Git calls run on
// the host.
//
// Programs from the user's global or system configuration keep working, except
// hooks, and so do the stock git-lfs filter commands wherever they are set. dir is the
// directory Git will work in. Commands that talk to a remote keep the
// repository's transport settings: they run only after an explicit approval.
func SafeArgs(ctx context.Context, dir string, args ...string) ([]string, error) {
	options := []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "log.showSignature=false",
		"-c", "diff.ignoreSubmodules=dirty",
		"-c", "diff.submodule=short", // "diff" runs git diff inside the submodule
		"-c", "submodule.recurse=false",
		"-c", "maintenance.auto=false", // gc.recentObjectsHook names a program
		"-c", "gc.auto=0",
	}
	index := subcommandIndex(args)
	if index < 0 {
		return slices.Concat(options, args), nil
	}
	subcommand := args[index]
	switch subcommand {
	case "clone", "ls-remote":
		return slices.Concat(options, args), nil
	case "push", "fetch", "pull":
		overrides, err := remoteProgramOverrides(ctx, dir)
		if err != nil {
			return nil, err
		}
		return slices.Concat(options, overrides, args), nil
	}
	for _, protocol := range []string{"", "file.", "git.", "ssh.", "http.", "https.", "ext."} {
		options = append(options, "-c", "protocol."+protocol+"allow=never")
	}
	switch subcommand {
	case "rev-parse", "rev-list", "symbolic-ref", "remote", "ls-files", "check-ignore", "config":
		return slices.Concat(options, args), nil // these start no other program
	}

	entries, err := programSettings(ctx, dir)
	if err != nil {
		return nil, err
	}
	var flags []string
	switch subcommand {
	case "diff", "diff-tree", "diff-index", "diff-files":
		flags = []string{"--no-ext-diff", "--no-textconv", "--ignore-submodules=dirty"}
	case "log", "show":
		flags = []string{"--no-ext-diff", "--no-textconv"}
	case "blame", "annotate":
		flags = []string{"--no-textconv"}
	case "status":
		flags = []string{"--ignore-submodules=dirty"}
	case "branch": // reference hooks, and gpg when branch.sort asks for a signature
	default:
		// The remaining commands can look inside submodules no matter what, and
		// then run git status there. Options given here reach that process.
		nested, err := submoduleProgramSettings(ctx, dir, map[string]bool{})
		if err != nil {
			return nil, err
		}
		entries = append(entries, nested...)
		if subcommand == "checkout" || subcommand == "switch" {
			// The list of local changes would cover submodules that only the
			// target branch has, so their settings are not known here.
			flags = []string{"--quiet"}
		}
	}
	// Storing content without its clean filter would corrupt it silently, so
	// commands that write blobs fail on such a path instead.
	overrides, err := programOverrides(entries, subcommand == "add" || subcommand == "commit")
	if err != nil {
		return nil, err
	}
	return slices.Concat(options, overrides, args[:index+1], flags, args[index+1:]), nil
}

// SafeEnv is SafeArgs for programs that call Git themselves, such as gh. It
// returns the options as GIT_CONFIG_* variables. Remote access stays possible.
func SafeEnv(ctx context.Context, dir string) (map[string]string, error) {
	overrides, err := remoteProgramOverrides(ctx, dir)
	if err != nil {
		return nil, err
	}
	options, err := SafeArgs(ctx, dir)
	if err != nil {
		return nil, err
	}
	options = append(options, overrides...)
	env := map[string]string{"GIT_CONFIG_COUNT": strconv.Itoa(len(options) / 2)}
	for i := 0; i < len(options); i += 2 {
		key, value, _ := strings.Cut(options[i+1], "=")
		n := strconv.Itoa(i / 2)
		env["GIT_CONFIG_KEY_"+n], env["GIT_CONFIG_VALUE_"+n] = key, value
	}
	return env, nil
}

// remoteProgramOverrides is programOverrides without the settings that a
// connection to the remote needs.
func remoteProgramOverrides(ctx context.Context, dir string) ([]string, error) {
	entries, err := programSettings(ctx, dir)
	if err != nil {
		return nil, err
	}
	// gh runs git status, and push.recurseSubmodules pushes submodules.
	nested, err := submoduleProgramSettings(ctx, dir, map[string]bool{})
	if err != nil {
		return nil, err
	}
	entries = slices.DeleteFunc(append(entries, nested...), func(e programSetting) bool {
		return strings.HasPrefix(e.key, "core.") || strings.HasPrefix(e.key, "credential.")
	})
	return programOverrides(entries, false)
}

func subcommandIndex(args []string) int {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-C" || arg == "-c" || arg == "--git-dir" || arg == "--work-tree" || arg == "--namespace":
			i++
		case !strings.HasPrefix(arg, "-"):
			return i
		}
	}
	return -1
}

type programSetting struct {
	repository bool // set by the repository rather than by the user
	submodule  bool // read from a submodule, where Git only runs status
	key, value string
}

func programSettings(ctx context.Context, dir string) ([]programSetting, error) {
	output, err := queryGit(ctx, dir, "config", "--show-scope", "-z", "--get-regexp", repositoryProgramKeys)
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil, nil // no such setting anywhere
	}
	if err != nil {
		return nil, fmt.Errorf("inspect Git configuration: %w", err)
	}
	return parseProgramSettings(output)
}

// parseProgramSettings reads `git config --show-scope -z` records: the scope, a
// NUL, then "key\nvalue" and another NUL.
func parseProgramSettings(output []byte) ([]programSetting, error) {
	if len(output) == 0 {
		return nil, nil
	}
	fields := bytes.Split(bytes.TrimSuffix(output, []byte{0}), []byte{0})
	if len(fields)%2 != 0 {
		return nil, errors.New("inspect Git configuration: unexpected output")
	}
	entries := make([]programSetting, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		scope := string(fields[i])
		key, value, _ := strings.Cut(string(fields[i+1]), "\n")
		entries = append(entries, programSetting{
			repository: scope != "global" && scope != "system" && scope != "command",
			key:        key, value: value,
		})
	}
	return entries, nil
}

// submoduleProgramSettings collects the settings of every checked-out submodule
// below dir. seen guards against cycles.
func submoduleProgramSettings(ctx context.Context, dir string, seen map[string]bool) ([]programSetting, error) {
	output, err := queryGit(ctx, dir, "ls-files", "--stage", "-z", "--", ":/")
	if err != nil {
		return nil, fmt.Errorf("list Git submodules: %w", err)
	}
	var entries []programSetting
	for record := range bytes.SplitSeq(output, []byte{0}) {
		meta, name, ok := bytes.Cut(record, []byte{'\t'})
		if !ok || !bytes.HasPrefix(meta, []byte("160000 ")) {
			continue
		}
		submodule := filepath.Join(dir, filepath.FromSlash(string(name)))
		if seen[submodule] {
			continue
		}
		seen[submodule] = true
		if _, err := os.Lstat(filepath.Join(submodule, ".git")); err != nil {
			continue // not checked out
		}
		for _, collect := range []func() ([]programSetting, error){
			func() ([]programSetting, error) { return programSettings(ctx, submodule) },
			func() ([]programSetting, error) { return submoduleProgramSettings(ctx, submodule, seen) },
		} {
			nested, err := collect()
			if err != nil {
				return nil, err
			}
			for i := range nested {
				nested[i].submodule = true
			}
			entries = append(entries, nested...)
		}
	}
	return entries, nil
}

func queryGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	args = append([]string{"-c", "core.fsmonitor=false", "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	wsl.ApplyGit(cmd, dir, append([]string{"git"}, args...))
	output, err := cmd.Output()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && len(exit.Stderr) > 0 {
		err = fmt.Errorf("%s: %w", bytes.TrimSpace(exit.Stderr), err)
	}
	return output, err
}

// programOverrides replaces what the repository set with the user's own value,
// or with Git's default when there is none.
func programOverrides(entries []programSetting, requireFilters bool) ([]string, error) {
	owned := make(map[string]string)
	var credentialHelpers []string
	var hooks, filters, ownFilters, mergeDrivers, others []string
	add := func(list *[]string, item string) {
		if !slices.Contains(*list, item) {
			*list = append(*list, item)
		}
	}
	lfsPrograms := slices.ContainsFunc(entries, func(e programSetting) bool {
		return e.repository && strings.HasPrefix(e.key, "lfs.") &&
			(strings.HasPrefix(e.key, "lfs.extension.") || strings.HasPrefix(e.key, "lfs.customtransfer.") ||
				strings.HasSuffix(e.key, "standalonetransferagent"))
	})
	if lfsPrograms {
		add(&filters, "lfs")
		add(&ownFilters, "lfs")
	}
	resetCredentials := false
	for _, entry := range entries {
		key := entry.key
		section, rest, _ := strings.Cut(key, ".")
		dot := strings.LastIndexByte(rest, '.')
		name, variable := "", rest // the name can be empty even when there is one
		if dot >= 0 {
			name, variable = rest[:dot], rest[dot+1:]
		}
		if section == "hook" && dot >= 0 {
			add(&hooks, name) // the user's too, like the scripts in core.hooksPath
			continue
		}
		isHelper := strings.HasPrefix(key, "credential.") && strings.HasSuffix(key, ".helper")
		if !entry.repository || isStockLFSFilter(key, entry.value) {
			if lfsPrograms && strings.HasPrefix(key, "filter.lfs.") {
				continue // git-lfs itself would run the repository's programs
			}
			if isHelper {
				credentialHelpers = append(credentialHelpers, "-c", key+"="+entry.value)
			}
			owned[key] = entry.value
			continue
		}
		switch {
		case section == "filter" && dot >= 0:
			add(&filters, name)
			if !entry.submodule {
				add(&ownFilters, name)
			}
		case section == "merge" && dot >= 0 && variable == "driver":
			add(&mergeDrivers, name)
		case section == "core", section == "gpg" && (variable == "program" || variable == "defaultkeycommand"):
			add(&others, key)
		case isHelper:
			resetCredentials = true
		}
	}

	var options []string
	set := func(key, fallback string) {
		value := owned[key]
		if value == "" {
			value = fallback
		}
		options = append(options, "-c", key+"="+value)
	}
	for _, name := range slices.Concat(hooks, filters, mergeDrivers) {
		if strings.ContainsAny(name, "=\r\n") {
			return nil, fmt.Errorf("unsupported Git hook or driver name %q", name)
		}
	}
	for _, hook := range hooks {
		options = append(options, "-c", "hook."+hook+".enabled=false")
	}
	for _, driver := range filters {
		prefix := "filter." + driver + "."
		set(prefix+"clean", "")
		set(prefix+"smudge", "")
		set(prefix+"process", "")
		if requireFilters && slices.Contains(ownFilters, driver) {
			options = append(options, "-c", prefix+"required=true")
		} else {
			set(prefix+"required", "false")
		}
	}
	for _, driver := range mergeDrivers {
		set("merge."+driver+".driver", "git merge-file %A %O %B") // Git's own text merge
	}
	for _, key := range others {
		set(key, map[string]string{
			"core.sshcommand": "ssh", "gpg.program": "gpg", "gpg.openpgp.program": "gpg",
			"gpg.x509.program": "gpgsm", "gpg.ssh.program": "ssh-keygen",
		}[key])
	}
	if resetCredentials {
		// An empty value clears the helpers read so far.
		options = append(options, "-c", "credential.helper=")
		options = append(options, credentialHelpers...)
	}
	return options, nil
}

// isStockLFSFilter recognizes what `git lfs install --local` writes.
func isStockLFSFilter(key, value string) bool {
	switch key {
	case "filter.lfs.clean":
		return value == "git-lfs clean -- %f" || value == "git-lfs clean %f" // written by older versions
	case "filter.lfs.smudge":
		return value == "git-lfs smudge -- %f" || value == "git-lfs smudge --skip -- %f" ||
			value == "git-lfs smudge %f" || value == "git-lfs smudge --skip %f"
	case "filter.lfs.process":
		return value == "git-lfs filter-process" || value == "git-lfs filter-process --skip"
	case "filter.lfs.required":
		return value == "true"
	}
	return false
}
