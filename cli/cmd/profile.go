package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"mindfs/internal/profile"
)

// `mindfs profile ...` 是管理端命令：只读写 profile 指针与状态，不启动服务、
// 不重启服务。切换后由服务下次启动时生效，所以 activate 输出 restart_required。
func runProfileCommand(args []string, stdout io.Writer) (bool, error) {
	if len(args) == 0 || args[0] != "profile" {
		return false, nil
	}
	if len(args) < 2 {
		return true, errors.New(profileUsage)
	}
	store, err := profileStore()
	if err != nil {
		return true, err
	}
	switch args[1] {
	case "list":
		return true, runProfileList(args[2:], stdout, store)
	case "status":
		return true, runProfileStatus(args[2:], stdout, store)
	case "activate":
		return true, runProfileActivate(args[2:], stdout, store)
	case "validate":
		return true, runProfileValidate(args[2:], stdout, store)
	default:
		return true, fmt.Errorf("未知 profile 子命令 %q\n%s", args[1], profileUsage)
	}
}

const profileUsage = `usage:
  mindfs profile list
  mindfs profile status [name]
  mindfs profile activate <name>
  mindfs profile validate [name]`

func profileStore() (*profile.Store, error) {
	dir, err := autoStartConfigDir()
	if err != nil {
		return nil, fmt.Errorf("profile: resolve config dir: %w", err)
	}
	return profile.NewStore(dir), nil
}

func runProfileList(args []string, stdout io.Writer, store *profile.Store) error {
	flags := flag.NewFlagSet("profile list", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return errors.New("usage: mindfs profile list")
	}
	list, err := store.List()
	if err != nil {
		return err
	}
	if len(list) == 0 {
		_, _ = fmt.Fprintln(stdout, "no profiles")
		return nil
	}
	_, _ = fmt.Fprintln(stdout, "NAME\tACTIVE\tROLE\tVALID\tLAST_GOOD\tPENDING")
	for _, item := range list {
		_, _ = fmt.Fprintf(stdout, "%s\t%t\t%s\t%t\t%t\t%t\n",
			item.Name, item.Active, item.Role, item.Valid, item.LastGood, item.Pending)
	}
	return nil
}

func runProfileStatus(args []string, stdout io.Writer, store *profile.Store) error {
	name, err := optionalProfileName("profile status", args)
	if err != nil {
		return err
	}
	status, err := store.Status(name)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "name: %s\n", status.Profile.Name)
	_, _ = fmt.Fprintf(stdout, "config: %s\n", status.Profile.ConfigPath)
	_, _ = fmt.Fprintf(stdout, "active: %t\n", status.Profile.Active)
	_, _ = fmt.Fprintf(stdout, "role: %s\n", status.Profile.Role)
	_, _ = fmt.Fprintf(stdout, "valid: %t\n", status.Profile.Valid)
	_, _ = fmt.Fprintf(stdout, "last_good_profile: %s\n", status.State.LastGoodProfile)
	_, _ = fmt.Fprintf(stdout, "last_good_at: %s\n", status.State.LastGoodAt)
	_, _ = fmt.Fprintf(stdout, "previous_good_profile: %s\n", status.State.PreviousGoodProfile)
	_, _ = fmt.Fprintf(stdout, "pending_profile: %s\n", status.State.PendingProfile)
	_, _ = fmt.Fprintf(stdout, "pending_at: %s\n", status.State.PendingAt)
	_, _ = fmt.Fprintf(stdout, "last_error: %s\n", status.State.LastError)
	for _, warning := range status.Profile.Warnings {
		_, _ = fmt.Fprintf(stdout, "warning: %s\n", warning)
	}
	return nil
}

func runProfileActivate(args []string, stdout io.Writer, store *profile.Store) error {
	if len(args) != 1 {
		return errors.New("usage: mindfs profile activate <name>")
	}
	name := strings.TrimSpace(args[0])
	if err := store.Activate(name); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "activated profile: %s\n", name)
	_, _ = fmt.Fprintln(stdout, "restart_required: start or restart mindfs for the new profile to take effect")
	return nil
}

func runProfileValidate(args []string, stdout io.Writer, store *profile.Store) error {
	name, err := optionalProfileName("profile validate", args)
	if err != nil {
		return err
	}
	if name == "" {
		sel, err := store.Resolve("")
		if err != nil {
			return err
		}
		if err := profile.ValidateFile(sel.ConfigPath); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "profile %q is valid (%s)\n", sel.Name, sel.ConfigPath)
		return nil
	}
	if err := store.Validate(name); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "profile %q is valid\n", name)
	return nil
}

func optionalProfileName(command string, args []string) (string, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		return "", fmt.Errorf("usage: mindfs %s [name]", command)
	}
	switch flags.NArg() {
	case 0:
		return "", nil
	case 1:
		return strings.TrimSpace(flags.Arg(0)), nil
	default:
		return "", fmt.Errorf("usage: mindfs %s [name]", command)
	}
}
