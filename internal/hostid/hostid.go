// Package hostid answers WHICH MACHINE AM I — one implementation, every consumer.
//
// 🔴 A HOSTNAME IS NOT AN IDENTITY. Machines provisioned from one image commonly
// report the SAME hostname, and cairn's local cache is PER-HOST and independently
// STALE: two machines holding the same scope can hold different entries in it at any
// given instant. The caches DO converge — the hosted pod is canonical and each
// machine's cache is a synced read-through copy — but nothing makes two caches agree at
// the moment a tool reads one of them, so a tool that reads such a cache and reports a
// GLOBAL fact ("the store has no `billing/` scope") is stating one machine's disk as
// though it were the fleet's. That is the defect this package exists to make
// un-writable: every consumer prints the identity of the machine it actually read.
//
// 🔴 WHY THE LABEL ALONE IS NOT ENOUGH. Label reads an operator-set environment
// variable and falls back to the hostname. Under a service manager that variable is
// typically set to something machine-specific; in an INTERACTIVE shell it is usually
// unset and the label degrades to the hostname — exactly the value that may be shared.
// So a header printing the label alone would read as coverage while providing none:
// identical on the very machines it is supposed to distinguish. ThisHost joins the
// readable label to the machine id, which is distinct per host by construction.
package hostid

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/ZacxDev/cairn/internal/pytext"
)

// MachineIDFiles is where the machine id is read from, in order. A package variable so
// a test can point a reader at synthetic files and exercise the REAL function, rather
// than re-implementing its shape check in the test — which would only ever prove the
// test agrees with itself.
var MachineIDFiles = []string{"/etc/machine-id", "/var/lib/dbus/machine-id"}

// machineIDShape is what `/etc/machine-id` is DEFINED to hold: 32 lowercase hex digits.
//
// 🔴 SHAPE-CHECKED, NOT JUST NON-EMPTY. Returning whatever junk a file happened to hold
// would make a caller's "does this prefix belong to this host" answer true for any
// prefix containing it — an error in the FALSE DATA-LOSS direction, which is the one
// that gets someone to act destructively.
var machineIDShape = regexp.MustCompile(`\A[0-9a-f]{32}\z`)

// MachineIDUnreadable is printed instead of an id when no file could be read or none had
// the right shape. A SENTENCE, not an empty string: the whole point of this package is
// that a host claim is never silently unqualified.
const MachineIDUnreadable = "machine-id-unreadable"

// HostLabelEnv is the environment consulted for a readable label, in precedence order. A
// slice rather than a hardcoded pair so a deployment can add its own without editing the
// function.
var HostLabelEnv = []string{"CAIRN_HOST", "ASIB_HOST", "ACTIVITY_HOST"}

// MachineIDDisplayChars is how much of the machine id ThisHost prints.
//
// 🔴 A PREFIX, NEVER THE WHOLE ID. `/etc/machine-id` is a stable, unique installation
// identifier, and this is a DISPLAY value: it lands in rendered headers and gets pasted
// into issues and pull requests routinely. A dozen hex characters separate machines with
// room to spare; the job is to tell a fleet apart, not to identify hardware. 🔴 It does
// NOT touch MachineID or Label — a caller that builds a storage key from the full id
// must keep doing so, since truncating a key prefix would repoint every future object,
// which is a data-loss shape rather than a privacy fix.
const MachineIDDisplayChars = 12

// StoreIsPerHost is the caveat clause every verdict about the store carries.
const StoreIsPerHost = "the store is read through a PER-HOST CACHE, only as fresh as " +
	"its last sync; this run read THIS machine's disk and consulted no other"

// StoreIsOneInstance is the clause the caveat GAINS when this host reads one of SEVERAL
// configured instances. It is a `%s` template and `StoreCaveat` is its only caller.
//
// 🔴 IT NAMES THE INSTANCE, NOT JUST THE FACT OF ROUTING. "several instances exist" leaves the
// reader with the question they started with; the alias is what makes an absence actionable —
// it says which store was consulted, so "look on the other one" is a command they can type.
const StoreIsOneInstance = "and this run read the `%s` instance ONLY — with more than one " +
	"instance configured, an absence here is also explainable by the scope living on " +
	"another instance, so it is NOT an absence from the fleet"

// StoreCaveat is the per-host caveat, extended when this host reads more than one instance.
//
// 🔴 THE EMPTY INSTANCE IS THE SINGLE-INSTANCE CASE AND MUST STAY BYTE-IDENTICAL. The POD
// renders with no instance context at all, and so does every client on a host with one
// instance configured; both must produce exactly the sentence this package's consumers, the
// oracle's `entry_shape.store_caveat` and two generated corpora already agree on. A caller
// passes an alias only when there IS more than one place the answer could have come from —
// which is a question about the instance COUNT, never about the presence of a routing table.
func StoreCaveat(instance string) string {
	if instance == "" {
		return StoreIsPerHost
	}
	return StoreIsPerHost + ", " + fmt.Sprintf(StoreIsOneInstance, instance)
}

var unsafeLabelChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// MachineID is the only reliable "which machine am I" signal available without config,
// or "" when no candidate file is readable or none parses. The caller decides what an
// unknown machine means; this never guesses.
func MachineID() string {
	for _, path := range MachineIDFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// ⚠ THE READ IS STRICT UTF-8 ON THE ORACLE, but the shape check refuses
		// everything a decode failure could produce, so an invalid byte cannot become an
		// accepted id either way. Bytes are compared directly for that reason.
		value := pytext.StripWhitespace(string(data))
		if machineIDShape.MatchString(value) {
			return value
		}
	}
	return ""
}

// Label is the READABLE name of this machine, for a human reading a header.
//
// 🔴 The fallback is the hostname, which may be SHARED across machines — which is
// precisely why ThisHost exists and why nothing should print this value on its own as a
// per-host claim.
func Label() string {
	label, _ := LabelAndSource()
	return label
}

// LabelFromHostname and LabelFromNothing are the two non-environment answers to "what decided
// the label": the hostname, or — when the hostname cannot be read either — nothing, and the label
// is the literal `unknown`. Every other source is the NAME of the HostLabelEnv variable that won.
const (
	LabelFromHostname = "hostname"
	LabelFromNothing  = "unknown"
)

// LabelAndSource is Label plus WHAT DECIDED IT: the HostLabelEnv name that won (first one whose
// value is not empty after whitespace is stripped), LabelFromHostname, or LabelFromNothing.
//
// 🔴 THE SOURCE IS PART OF THE ANSWER, NOT A DEBUGGING AID. A label taken from the hostname may be
// shared across machines (see ThisHost); a consumer keying anything by the label alone has to be
// able to tell that case from an operator-set one, and the label's bytes cannot say which it was.
func LabelAndSource() (label, source string) {
	for _, name := range HostLabelEnv {
		value := os.Getenv(name)
		if value != "" && pytext.StripWhitespace(value) != "" {
			return sanitizeLabel(pytext.StripWhitespace(value)), name
		}
	}
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		return sanitizeLabel("unknown"), LabelFromNothing
	}
	return sanitizeLabel(hostname), LabelFromHostname
}

func sanitizeLabel(value string) string {
	return unsafeLabelChars.ReplaceAllString(value, "-")
}

// ThisHost is an identity that DIFFERS between machines even on a hand-run:
// `<label>-<machine-id-prefix>`.
//
// It collapses to just the label when the label already carries the id (an
// operator-chosen shape, left as they set it), and to `<label>-machine-id-unreadable`
// when the id cannot be read at all — never to a bare, possibly-shared hostname that
// would read as a fact about the fleet.
func ThisHost() string {
	return Join(Label(), MachineID())
}

// Join is ThisHost's rule over a label and a machine id ALREADY READ, so a caller that reports all
// three (the `hostid` verb) reads the environment and the files ONCE and prints a `host` that is
// provably the join of the `label` and `machine_id` beside it — never a second read that could
// disagree with the first.
func Join(label, id string) string {
	if id == "" {
		return label + "-" + MachineIDUnreadable
	}
	if strings.Contains(label, id) {
		return label
	}
	return label + "-" + id[:MachineIDDisplayChars]
}

// StoreHostLine is `<indent>host: <identity>  (<the per-host caveat>)` — printed under
// every `store:` line, in ONE spelling.
//
// 🔴 ONE SEAM, because the reader and a writer describe the SAME directory: two
// spellings of "whose disk is this" would disagree the first time one of them was
// edited, and this is a claim about the SCOPE of every verdict below it.
//
// ⚠ `instance` IS LAST AND IS NOT ADJACENT TO `identity`, DELIBERATELY. Both are strings a
// caller supplies, and two adjacent string parameters is the shape that gets swapped silently;
// `indent` between them makes a transposition a visible nonsense rather than a wrong caveat.
// `""` is the single-instance host — see `StoreCaveat`.
func StoreHostLine(identity, indent, instance string) string {
	return indent + "host: " + identity + "  (" + StoreCaveat(instance) + ")"
}
