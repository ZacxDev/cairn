package client

import (
	"fmt"

	"github.com/ZacxDev/cairn/internal/hostid"
)

// HostID is `hostid [--json]`: WHICH MACHINE AM I, answered by `internal/hostid` — the one rule
// every rendered `host:` line already uses — so a consumer asks the client instead of keeping its
// own copy of the precedence (`CAIRN_HOST`, then `ASIB_HOST`, then `ACTIVITY_HOST`, then the
// hostname) and the machine-id shape check.
//
// The environment and the machine-id files are read ONCE: `host` is `hostid.Join` over the very
// `label` and `machine_id` printed beside it, so the three fields cannot disagree within one run.
//
// 🔴 `--json` CARRIES THE FULL MACHINE ID; THE TEXT FORM DOES NOT. The text form is a display value
// and gets pasted into issues, so it prints `host` (which holds only the
// `hostid.MachineIDDisplayChars`-character prefix) and never the whole id — `hostid`'s reason for
// truncating at all. A consumer that KEYS something by the id (a backup prefix written by a unit
// that expands the full id) needs every character, and asks for the document.
//
// Offline: no cache, no pod, no network, no configuration. Exit 0 always — an unreadable machine id
// is an answer (`machine_id: null`, `host` ending in `hostid.MachineIDUnreadable`), not a failure.
func HostID(env Env, opts Options) (int, error) {
	label, source := hostid.LabelAndSource()
	id := hostid.MachineID()
	host := hostid.Join(label, id)
	if opts.JSON {
		doc := hostIDDoc{Schema: JSONSchema, Verb: "hostid", Host: host, Label: label,
			LabelSource: source, LabelEnv: append([]string{}, hostid.HostLabelEnv...)}
		if id != "" {
			doc.MachineID = &id
		}
		if err := writeJSON(env.Stdout, doc); err != nil {
			return 0, err
		}
		return ExitOK, nil
	}
	fmt.Fprintf(env.Stdout, "host: %s\n", host)
	fmt.Fprintf(env.Stdout, "label: %s  (from %s)\n", label, source)
	return ExitOK, nil
}

type hostIDDoc struct {
	Schema int    `json:"schema"`
	Verb   string `json:"verb"`
	// Host is `hostid.ThisHost`'s answer: `<label>-<machine-id prefix>`, the label alone when it
	// already carries the id, or `<label>-machine-id-unreadable`.
	Host string `json:"host"`
	// Label is the sanitised readable label, and LabelSource what decided it: a LabelEnv name,
	// `hostname`, or `unknown` (no hostname either; the label is then `unknown`).
	Label       string `json:"label"`
	LabelSource string `json:"label_source"`
	// LabelEnv is the precedence the label was resolved under, first wins.
	LabelEnv []string `json:"label_env"`
	// MachineID is the FULL 32-hex machine id, or null when no candidate file held one.
	MachineID *string `json:"machine_id"`
}
