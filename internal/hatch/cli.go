package hatch

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"
)

var validName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
var now = time.Now
var interrupt = func(string) {}

const help = `Hatch — a home for your next experiment.

Commands:
  hatch                               Search projects (requires shell integration)
  hatch new <name>                    Create an empty project folder
  hatch list                          List projects, newest first
  hatch info <name>                   Show a project's details and location
  hatch path <name>                   Print only the project's absolute path
  hatch cd <name>                     Enter a project (requires shell integration)
  hatch shell-init <bash|zsh|fish>    Print shell initialization code
  hatch status <name> <status>        Update progress without changing files
  hatch promote <name> <target-path> [--trust-legacy-directory]
                                      Move a project out of experiments
  hatch remove <name> [--force] [--trust-legacy-directory]
                                      Move to trash and stop tracking
  hatch help                          Show this help
  hatch --version                     Show version (also: hatch version)

Examples:
  hatch new tiny-search
  hatch status tiny-search completed
  hatch promote tiny-search ~/work/tiny-search

Statuses:
  active      In progress (default for new projects)
  completed   Finished
  abandoned   Set aside

  Switch freely between these. Promoted projects stay listed, but cannot
  be changed or removed through Hatch.

  --trust-legacy-directory allows one-time promotion or removal of a legacy
  record created before directory identity tracking; it never overrides a
  recorded identity mismatch.

Path lookup fails with an error on stderr and no stdout if the name is
unknown, the location is unavailable, or recovery is uncertain.

Bare hatch searches project names through shell integration. Type literal text;
matching ignores case and allows gaps (MWA matches my-web-app).
Empty queries list alphabetically; searches rank exact names, prefixes,
substrings, then gapped matches. Matched characters are highlighted.
Backspace edits; Ctrl-U clears; Ctrl-R refreshes while preserving the query.
Query changes and refreshes select the first match.
Use Up/Down or Ctrl-P/Ctrl-N, Enter to enter, and Esc or Ctrl-C to cancel.
Enter is required for one match and does nothing with zero matches.
Changed or relocated selections refresh results and require another Enter.
Run hatch cd --help for shell setup; reload the integration after upgrading.

More details: https://github.com/xenoninja/hatch/blob/HEAD/docs/reference.md
`

// Execute runs a Hatch command with the given command-line arguments.
func Execute(args []string) error {
	if len(args) == 0 {
		return browse()
	}
	var usage string
	var wantArgs int
	var listing, changingStatus, promoting, removing, force, trustLegacy bool
	switch args[0] {
	case "help", "--help", "-h":
		if len(args) != 1 {
			return fmt.Errorf("expected hatch %s; use hatch --help", args[0])
		}
		_, err := fmt.Fprintf(os.Stdout, "hatch %s\n\n%s", version(), help)
		return err
	case "version", "--version":
		if len(args) != 1 {
			return fmt.Errorf("expected hatch %s; use hatch --help", args[0])
		}
		_, err := fmt.Fprintf(os.Stdout, "hatch %s\n", version())
		return err
	case "cd", "shell-init":
		return shellCommand(args)
	case "new", "info", "path":
		usage, wantArgs = args[0]+" <name>", 2
	case "list":
		usage, wantArgs, listing = "list", 1, true
	case "status":
		usage, wantArgs, changingStatus = "status <name> <status>", 3, true
	case "promote":
		usage, wantArgs, promoting = "promote <name> <target-path> [--trust-legacy-directory]", 3, true
		filtered := []string{args[0]}
		for _, arg := range args[1:] {
			if arg == "--trust-legacy-directory" && !trustLegacy {
				trustLegacy = true
				continue
			}
			filtered = append(filtered, arg)
		}
		args = filtered
	case "remove":
		usage, wantArgs, removing = "remove <name> [--force] [--trust-legacy-directory]", 2, true
		filtered := []string{args[0]}
		for _, arg := range args[1:] {
			if arg == "--force" && !force {
				force = true
				continue
			}
			if arg == "--trust-legacy-directory" && !trustLegacy {
				trustLegacy = true
				continue
			}
			filtered = append(filtered, arg)
		}
		args = filtered
	default:
		return fmt.Errorf("unknown command %q\nRun 'hatch help' for available commands and examples.", args[0])
	}
	if !force && !trustLegacy && len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		_, err := fmt.Fprintf(os.Stdout, "hatch %s\n\n%s", version(), help)
		return err
	}
	if len(args) != wantArgs {
		return fmt.Errorf("expected hatch %s; use hatch %s --help", usage, args[0])
	}
	if promoting && strings.HasPrefix(args[2], "-") {
		return fmt.Errorf("unexpected promotion option %q: prefix a path starting with '-' with ./ or use hatch promote --help", args[2])
	}
	var name string
	if !listing {
		name = args[1]
		if !validName.MatchString(name) {
			return fmt.Errorf("invalid name %q: use lowercase ASCII letters or digits separated by single hyphens", name)
		}
	}
	root, experiments, err := storageDirectories()
	if err != nil {
		return err
	}
	if removing {
		return removeProject(root, experiments, name, force, trustLegacy)
	}
	store, err := openStore(root, experiments, args[0] == "new")
	if err != nil {
		return err
	}
	if store == nil {
		if listing {
			return printList(nil)
		}
		return fmt.Errorf("unknown experimental project %q", name)
	}
	defer store.close()
	if err := store.reconcile(); err != nil {
		return err
	}
	if listing {
		projects, err := store.list()
		if err != nil {
			return err
		}
		return printList(projects)
	}
	var p project
	if args[0] == "new" {
		p, err = store.create(name, now().In(time.Local).Format("2006-01-02"))
	} else if promoting {
		p, err = store.promote(name, args[2], trustLegacy)
	} else if changingStatus {
		p, err = store.changeStatus(name, args[2])
	} else {
		p, err = store.info(name)
	}
	if err != nil {
		return err
	}
	if args[0] == "path" {
		if info, err := os.Stat(p.Location); err != nil || !info.IsDir() {
			return fmt.Errorf("project location unavailable or not a directory: %s", p.Location)
		}
		_, err := fmt.Fprintln(os.Stdout, p.Location)
		return err
	}
	if _, err := fmt.Fprintf(os.Stdout, "Name: %s\nCreated: %s\nStatus: %s\nLocation: %s\n", p.Name, p.Date, p.Status, p.Location); err != nil {
		return err
	}
	warnLocation(p)
	return nil
}

func printList(projects []project) error {
	if len(projects) == 0 {
		_, err := fmt.Fprintln(os.Stdout, "No experimental projects tracked.")
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "NAME\tCREATED\tSTATUS"); err != nil {
		return err
	}
	for _, p := range projects {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n", p.Name, p.Date, p.Status); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, p := range projects {
		warnLocation(p)
	}
	return nil
}

func warnLocation(p project) {
	if info, err := os.Stat(p.Location); err != nil || !info.IsDir() {
		fmt.Fprintf(os.Stderr, "warning: project location unavailable or not a directory: %s\n", p.Location)
	}
}
