// Command cairn-ui is the browser surface: the SECOND binary the pod's control
// plane serves, and the one that renders HTML.
//
// 🔴 IT IS DEPLOYED, AND THE CLAIM THAT IT WAS NOT IS RETRACTED RATHER THAN EDITED AWAY.
// This comment read "IT IS DEPLOYED BY NOTHING … `apps` has no entry for it, and no manifest
// in this repository deploys it", and both halves of the second sentence are still true and
// no longer add up to the first: the manifest lives in the operator's GitOps repository, not
// here, so "no manifest HERE" was never evidence about what is running. `packages.ui-image`
// publishes it and a cluster pulls it. ⚠ The route COUNT is deliberately not restated here
// either — it was "Seven routes" across two changes that added rows. The number is whatever
// `ui.DeclaredRoutes()` says, which the startup line prints.
//
// It carries the entries page, the sign-in pair with server-side revocable cookie sessions,
// a GitHub sign-in through the operator's Supabase/GoTrue, one static stylesheet, and the
// share flow — over ONE authentication chain and one rendering path.
//
// ⚠ THIS COMMENT SAID "IT IS PHASE A … Cookie sessions, the sign-in flow and the screens
// are later phases; none of them are here" THROUGH THE TWO PHASES THAT ADDED THEM. It is
// the canonical site for a Go reader — `go doc ./cmd/cairn-ui`.
//
// ⚠ AND THIS COMMENT CLAIMED TO BE "the last copy of that claim standing", WHICH WAS
// ITSELF FALSE — a round auditing the sweep found `flake.nix`'s `meta.description` still
// shipping "phase A: one page", which is what `nix flake show` and `nix search` render and
// is more visible than any Go doc comment. Two sweeps in a row asserted completeness and
// missed a site; the lesson is to name where you LOOKED rather than to claim you finished.
//
// 🔴 AND IT IS A SEPARATE BINARY RATHER THAN ROUTES ON `cmd/cairn-server`, WHICH IS
// WHAT KEEPS THE POD'S SERVED CONTRACT AND ITS DEPENDENCY SET BOTH UNMOVED.
// `api.DeclaredRoutes()` and `tests/conformance/requests.json` are byte-unchanged by
// this commit, and `internal/depspolicy`'s import ban is what makes "the HTML
// library is not in the pod's binary" a measured fact rather than a hope.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/ZacxDev/cairn/internal/netid"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ZacxDev/cairn/internal/arcs"
	"github.com/ZacxDev/cairn/internal/authz"
	"github.com/ZacxDev/cairn/internal/codesrc"
	"github.com/ZacxDev/cairn/internal/control"
	"github.com/ZacxDev/cairn/internal/control/tokenfile"
	"github.com/ZacxDev/cairn/internal/envalias"
	"github.com/ZacxDev/cairn/internal/identity"
	// 🔴 THE ONLY IMPORT IN THIS PROGRAM THAT REACHES A THIRD-PARTY MODULE THROUGH A
	// NON-RENDERING PACKAGE, AND IT IS ADMISSIBLE FOR A MEASURED REASON. `internal/pgstore`
	// links `lib/pq`; `internal/depspolicy.LinkedBinaryRoots` is `cmd/cairn` and
	// `cmd/cairn-server` and DELIBERATELY not this binary, which is the clause that lets
	// this edge exist. The ban is what keeps the driver out of the pod and the CLI — an
	// allowlist entry alone would be satisfied by a tree where `internal/api` imported it
	// on every route.
	"github.com/ZacxDev/cairn/internal/pgstore"
	"github.com/ZacxDev/cairn/internal/plugins"
	"github.com/ZacxDev/cairn/internal/presence"
	"github.com/ZacxDev/cairn/internal/transcript"
	"github.com/ZacxDev/cairn/internal/transcript/archive"
	"github.com/ZacxDev/cairn/internal/ui"
	"github.com/ZacxDev/cairn/internal/worker"
)

const (
	defaultStore     = "/data"
	defaultTokenFile = "/run/secrets/subsystem-store/token"
	defaultPort      = 8103

	// defaultSessionFile is where the browser session table lives.
	//
	// 🔴 IT IS NOT UNDER THE STORE ROOT, AND THAT IS DELIBERATE. `/data` is the notes
	// volume: `store.LoadStore` enumerates it, `server/seed.sh` replaces its contents
	// through `tar -xf -`, and `/snapshot` serves it. A session table under it would
	// be a set of live credentials inside a directory whose documented operations are
	// "enumerate" and "overwrite wholesale". A separate path means the deployment has
	// to mount a second writable volume — which `OpenFileSessionStore` refuses loudly
	// at startup if it did not, rather than discovering it at the first sign-in.
	defaultSessionFile = "/var/lib/cairn-ui/sessions"

	// envSessionFile is the `-session-file` flag's environment spelling.
	//
	// ⚠ A CONSTANT RATHER THAN THE LITERAL ITS SIBLINGS USE, BECAUSE IT HAS TWO READERS:
	// `envOr` resolves the value, and `sessionFileWasConfigured` asks whether the operator
	// wrote one at all. Two spellings of a name that appears in an operator-facing NOTE is
	// how a message ends up naming a variable nobody set.
	envSessionFile = "CAIRN_UI_SESSION_FILE"

	// EnvSupabaseRedirectURL is the absolute URL of THIS surface's OAuth callback route,
	// and it is what arms the provider sign-in.
	//
	// 🔴 IT IS READ HERE RATHER THAN IN `internal/identity`'s LEDGER, AND THAT IS A DECISION
	// WITH A COST. The ledger's `armed` question is "is this BACKEND half-configured", and
	// the backend is `SupabaseJWT` — a verifier that needs no callback URL and is wanted by
	// the POD, which has no sign-in flow at all. A row in `supabaseEnv` would therefore arm
	// the pod's Supabase backend from a variable the pod cannot use, and
	// `supabaseFromEnv` would have to read a value `SupabaseConfig` has no field for. The
	// cost is that this name is outside the blank-policy sweep, and it is paid the same way
	// `EnvUIControlJournal` pays it: read raw, and judged with
	// `identity.ValueReducesToNothing` — the exported predicate, never a fresh
	// `strings.TrimSpace`, because 32 zero-width runes are not whitespace and this
	// repository has already measured a live bypass at that spelling.
	//
	// ⚠ IT MUST ALSO APPEAR IN THE PROVIDER'S `GOTRUE_URI_ALLOW_LIST`. The path half is
	// `ui.OAuthCallbackPath`; the origin half is this deployment's and nothing in this
	// process can derive it — see `identity.ErrSupabaseOAuthNoRedirect`.
	EnvSupabaseRedirectURL = "CAIRN_SUPABASE_REDIRECT_URL"

	// ⚠ THERE IS NO `CAIRN_SUPABASE_ANON_KEY`, AND ITS ABSENCE IS A DELETION RATHER THAN A
	// GAP. A draft of this change read a project key here, inline or from a file, because a
	// HOSTED Supabase project's API gateway refuses the token endpoint without one. This
	// deployment runs GoTrue SELF-HOSTED with no such gateway and declined the variable in
	// its own manifest, so the pair had a both-set refusal, a file reader, a
	// trailing-newline ruling and two tests and NO consumer — and the `_FILE` spelling would
	// have been the FIRST secret this pod mounts. `identity.SupabaseOAuth.Exchange` records
	// the symptom that would call for it back.

	// EnvUIControlJournal is the `-control-journal` flag's environment spelling.
	//
	// 🔴 IT IS A CONSTANT AND ITS SIBLINGS ARE STRING LITERALS, BECAUSE THIS ONE IS READ
	// TWICE — once for the value and once by the blank policy that refuses a value which
	// reduces to nothing. Two spellings of a name a refusal quotes back at the operator is
	// how a refusal ends up naming a variable nobody set.
	EnvUIControlJournal = "CAIRN_UI_CONTROL_JOURNAL"

	// EnvUIDatabase is the `-db-dsn` flag's environment spelling: the PostgreSQL
	// connection string holding this surface's MUTABLE state.
	//
	// 🔴 IT IS ONE VARIABLE FOR BOTH TABLES, AND THAT IS A DECISION RATHER THAN A
	// CONVENIENCE. `internal/pgstore` holds the session table AND the invite table, and
	// the two are the same kind of state — mutable, high-churn, authoritative about
	// nothing historical, read only by this binary. Two variables would let a deployment
	// put them in two places, which buys nothing and costs a second pool, a second
	// migration ledger and a configuration that can be half-right. ⚠ The consequence,
	// stated here rather than discovered: setting this MOVES THE SESSION TABLE, so the
	// first start with a DSN signs every open browser out once. Nothing is lost — a
	// session is a cookie, not a record — but somebody has to be told before the deploy.
	//
	// 🔴 IT IS READ RAW, FOR `EnvUIControlJournal`'S REASON AND WITH THE SAME
	// CONSEQUENCE. `envalias.blank` is `TrimSpace(v) == ""`, so a whitespace-only value
	// resolves to "not set" — and "not set" here is a surface that comes up serving, with
	// the session table back on the local file and `GET /invite` telling every reader the
	// deployment holds no invitation store, while `/healthz` answers 200. That is the
	// same looks-healthy-serves-nobody shape `controlJournalDefault` exists against, so
	// it gets the same refusal. See `databaseDSNDefault`; both names are in
	// `rawEnvNames`, which is what `TestTheRawReadVariablesAreNotInTheAliasLedger` holds
	// the raw reads to.
	//
	// ⚠ PREFER THE ENVIRONMENT TO THE FLAG FOR THIS ONE. A DSN carries a password, and a
	// flag value is in `argv` — readable from `/proc/<pid>/cmdline` by anything that can
	// see the process. The flag exists because every other knob here has one and a
	// hand-run bring-up against a throwaway database is the case it serves; a deployment
	// should mount this from a secret. Nothing in this program ECHOES the value either
	// way — `pgstore.Open`'s errors deliberately omit it, and so do the refusals below.
	EnvUIDatabase = "CAIRN_UI_DB_DSN"

	// exitConfig is sysexits.h EX_CONFIG, the same code `cmd/cairn-server` uses and
	// for the same reason: a surface that came up misconfigured is worse than one
	// that did not come up, because it looks healthy.
	exitConfig = 78

	// authorityMaxAge is the staleness BOUND the cache declares. It bounds the
	// report, never the reads — see `control.CacheOptions.MaxAge`.
	authorityMaxAge = 5 * time.Minute

	// dbConnectTimeout bounds the startup connect, and without it this whole refusal is
	// a refusal that may never arrive.
	//
	// 🔴 A STARTUP GUARD THAT CAN HANG FOREVER IS NOT A STARTUP GUARD. `lib/pq` has no
	// default `connect_timeout` — the DSN parameter is unset unless somebody writes it —
	// so a DSN naming a host that DROPS packets (a wrong address inside a cluster, a
	// NetworkPolicy with no rule for this pod) leaves `PingContext` waiting on the
	// kernel's TCP retry schedule, which is minutes. The pod is then neither up nor
	// refusing: no listener, no `/healthz`, and one line of output that says it is
	// connecting. That reads as a hung image rather than as a configuration error, which
	// is strictly worse than the 78 this bound produces. ⚠ A REFUSED connection needs
	// none of this — it returns immediately — so the bound is about the silent failure,
	// not the loud one.
	//
	// ⚠ IT COVERS THE MIGRATION TOO, because `pgstore.Open` applies the schema before it
	// returns. That is deliberate: a `CREATE TABLE` blocked behind another connection's
	// lock is the same observable as a dial that never answers, and the same refusal is
	// the right answer to both.
	dbConnectTimeout = 10 * time.Second
)

// refreshInterval is how often the authority is re-read, so a scope directory created out
// of band becomes visible — and a journal record dropped since the last read gets
// announced — without a restart.
//
// ⚠ A `var` RATHER THAN A `const`, AND THE ONLY ASSIGNMENT IS IN `main_test.go`. The same
// shape `cmd/cairn-server` uses and with the same discipline: the production value is 30 s,
// a test child shortens it through an environment variable read in `_test.go` and NOWHERE
// in this program, and it is deliberately not a flag — a knob whose only caller is a test
// is a configuration surface an operator would find and nobody supports. What it buys is
// that the refresh loop has a GATE at all: the loop is inside `main`, so a guard on it has
// to run the binary, and a binary that took 30 s per observation would not have one.
var refreshInterval = 30 * time.Second

func main() {
	// Same position and the same reason as `cmd/cairn-server`: a `flag.String` default is
	// evaluated at the call, so the notice has to precede the value it is about. This
	// surface has no reload stream and so no sanitiser to route it through — the line is
	// the ledger's own text and interpolates nothing caller-supplied.
	envalias.WarnOnce(envalias.OSDeprecations(), func(line string) {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+line)
	})

	store := flag.String("store", envOr("CAIRN_STORE_ROOT", defaultStore), "store root")
	host := flag.String("host", envOr("CAIRN_UI_HOST", "0.0.0.0"), "listen address")
	port := flag.Int("port", envInt("CAIRN_UI_PORT", defaultPort), "listen port")
	tokenFile := flag.String("token-file", envOr("CAIRN_TOKEN_FILE", defaultTokenFile),
		"path to the token file this surface authenticates against")
	sessionFile := flag.String("session-file", envOr(envSessionFile, defaultSessionFile),
		"path to the browser session table; IGNORED when -db-dsn is set, because the table moves there")
	sessionTTL := flag.Duration("session-ttl", envDuration("CAIRN_UI_SESSION_TTL", identity.DefaultSessionTTL),
		"absolute lifetime of a browser session")
	// 🔴 THE CONTROL JOURNAL IS WHAT LETS THE SHARE FLOW WRITE, AND IT REPLACES THE
	// TOKEN-FILE PROJECTION RATHER THAN SITTING BESIDE IT. Two authorities would be two
	// answers to "who may see what" — the thing `internal/control` exists to have
	// exactly one of — so this flag SWITCHES the authority instead of adding one. With
	// it unset the surface behaves as it did before the share flow, and the share pages
	// announce on every load that no share can be recorded here.
	//
	// 🔴 A SENTENCE STOOD HERE THAT WAS FALSE, AND IT IS RETRACTED RATHER THAN REPLACED.
	// It read: "the reads work, and a share attempt is refused with
	// `control.ErrAuthorityReadOnly`, which the page renders as a sentence naming the real
	// cause rather than as a permission problem the operator would go hunting for."
	// `internal/control/tokenfile` confers `admin` on NOBODY, so on a token-file
	// deployment no scope is administrable: the scope page answers 404, and `POST /share`
	// is refused **403** on authority before the sentinel is ever reached. The index read
	// does still work and does carry the banner — that half is real. ⚠ This is the THIRD
	// site of one retraction: the same claim was corrected in `README.md`, then in
	// `internal/ui/server.go`, and left standing here both times.
	//
	// 🔴 AND ITS DEFAULT IS NOT `envOr`, BECAUSE `envOr` CANNOT SEE THE VALUE THIS GUARD
	// IS ABOUT. `envalias.blank` is `TrimSpace(v) == ""`, so a whitespace-only
	// `CAIRN_UI_CONTROL_JOURNAL` resolves to `""` — "not set" — and this surface would
	// come up on the token-file projection, which confers `admin` on NOBODY. See
	// `controlJournalDefault`; the error is reported after `flag.Parse` so `-h` still works.
	journalDefault, journalErr := controlJournalDefault(os.Getenv)
	controlJournal := flag.String("control-journal", journalDefault,
		"path to the control journal; without one the authority is the token file and no share can be recorded")
	// 🔴 THE DSN IS WHAT MAKES AN INVITATION HOLDABLE, AND IT MOVES THE SESSION TABLE WITH
	// IT. Both tables are `internal/pgstore`'s and both are this surface's mutable state;
	// see `EnvUIDatabase` for why they are one variable and for what the move costs.
	// Without it this binary behaves exactly as it did before: sessions in `-session-file`,
	// `Inviting` nil, and the invite rows answering `ui.NoInviteStore`.
	//
	// 🔴 AND ITS DEFAULT IS NOT `envOr`, FOR `-control-journal`'S REASON — a whitespace
	// value would resolve to "not set" and this surface would come up with no invitation
	// store while the operator's manifest said otherwise. See `databaseDSNDefault`.
	// 🔴 THE ARC JOURNAL IS THE POD'S FLAG AND THE POD'S VARIABLE, READ THE POD'S WAY. Same name
	// (`-arc-journal`), same environment spelling (`$CAIRN_ARC_JOURNAL`, `arcs.EnvJournal`), same
	// `envOr` default, same blank refusal and the same inside-the-store refusal below — one
	// operator line configures both binaries, and a second policy here would be a second answer
	// to "is the registry configured". The difference is the MOUNT, not the flag: the UI reads
	// the file and never writes it, so its volume is mounted READ-ONLY.
	arcJournal := flag.String("arc-journal", envOr(arcs.EnvJournal, ""),
		"the arc registry's journal (a FILE), READ-ONLY here — the pod writes it. NO DEFAULT: unset, "+
			"the scope page's arcs card and the arc page say registrations are unconfigured. 🔴 IT MUST "+
			"RESOLVE OUTSIDE -store — this surface refuses to start otherwise, for the pod's reason")
	// 🔴 PRESENCE (S2): THREE LISTENER FLAGS THAT ARM ONE THING TOGETHER, AND A MINT MODE. No
	// default and no environment spelling — see `presence.go` beside this file for why, and for
	// the refusals each combination gets.
	presenceAddr := flag.String(flagPresenceAddr, "",
		"host:port of the SECOND listener serving the two presence agent routes. NO DEFAULT: unset, there is no "+
			"listener. Needs -"+flagPresenceTokens+" and -"+flagPresenceOwner+"; assumes ONE replica (state is in memory)")
	presenceTokens := flag.String(flagPresenceTokens, "",
		"the presence token file (digests only), re-read on every agent request so deleting a row revokes it")
	presenceOwner := flag.String(flagPresenceOwner, "",
		"<kind>:<id> of this instance's SOLE presence owner; a token row for anybody else is refused. With -"+
			flagIssuePresence+" it may also be an email or a project name, resolved once")
	issuePresence := flag.String(flagIssuePresence, "",
		"push|claim: mint ONE presence token for -"+flagPresenceOwner+" on -"+flagPresenceHost+
			", append its digest to -"+flagPresenceTokens+", print the token once on stdout, and exit")
	presenceHost := flag.String(flagPresenceHost, "",
		"the ONE host label a token minted by -"+flagIssuePresence+" is bound to")
	// 🔴 THE WORKER LISTENER AND THE TRANSCRIPT STORE (S3 of the transcripts plan): SIX FLAGS THAT
	// CONFIGURE ONE THING TOGETHER, ONE THAT ARMS CAPTURE, AND A MINT MODE. No default and no
	// environment spelling — see `worker.go` beside this file for why and for each refusal.
	workerAddr := flag.String(flagWorkerAddr, "",
		"host:port of the WORKER listener (capture uploads). NO DEFAULT: unset, there is no listener. Needs -"+
			flagWorkerTokens+", -"+flagWorkerOwner+", -"+flagTranscriptDir+", -"+flagTranscriptRetention+" and -"+
			flagTranscriptQuota+"; assumes ONE replica")
	workerTokens := flag.String(flagWorkerTokens, "",
		"the worker token file (digests only), re-read on every request so deleting a row revokes it")
	workerOwner := flag.String(flagWorkerOwner, "",
		"<kind>:<id> of this instance's SOLE capture owner; a token row for anybody else is refused")
	transcriptDir := flag.String(flagTranscriptDir, "",
		"the transcript store's DIRECTORY; it must exist and must resolve OUTSIDE -store")
	transcriptRetention := flag.String(flagTranscriptRetention, "",
		"how long a session is kept after its last upload (`90d`, or a Go duration); REQUIRED with the listener")
	transcriptQuota := flag.String(flagTranscriptQuota, "",
		"the instance's transcript byte ceiling (`20GB`, `20GiB`); uploads past it answer 507; REQUIRED with the listener")
	armCapture := flag.Bool(flagArmCapture, false,
		"ARM transcript capture. Unset — the default, and every instance today (operator decision O16) — every upload "+
			"answers 503 and nothing is stored. Set it only once the plan's arming preconditions hold (S11's read "+
			"ledger; S3b's agent upload and e2e gate have landed; "+
			"O15's held-back gate is WAIVED by operator decision O17, not passed)")
	singleUser := flag.Bool(flagSingleUser, false,
		"SINGLE-USER transcript reads: EVERY narrowed credential of a session's uploader reads that session, "+
			"including owner-only ones, WHATEVER its scope or verb narrowing — a write-only bot token included. "+
			"The uploader is the session's recorded owner, which is the -"+flagWorkerOwner+" at upload time. "+
			"Unset — the default — a narrowed credential reads only sessions whose every scope it was narrowed "+
			"to. Other principals are unaffected, and listing, plugin opt-out and deletion are unchanged either "+
			"way. Set it only where every narrowed credential the owner holds is trusted with every transcript. "+
			"Needs the worker listener")
	issueWorker := flag.String(flagIssueWorker, "",
		"capture: mint ONE worker token for -"+flagWorkerOwner+" on -"+flagWorkerHost+
			", append its digest to -"+flagWorkerTokens+", print the token once on stdout, and exit")
	workerHost := flag.String(flagWorkerHost, "",
		"the ONE host label a token minted by -"+flagIssueWorker+" is bound to")
	// 🔴 THE PLUGIN REGISTRY AND ITS TOGGLE JOURNAL (S5 of the transcripts plan): two flags that
	// configure ONE thing together, only with the worker listener, NO default and no environment
	// spelling — see `plugins.go` beside this file.
	pluginRegistry := flag.String(flagPluginRegistry, "",
		"the plugin REGISTRY (a JSON file of manifests). NO DEFAULT: unset, no plugin exists here. Registering a "+
			"plugin is the instance-level decision; every toggle starts OFF. Needs -"+flagPluginJournal+" and the worker listener")
	pluginJournal := flag.String(flagPluginJournal, "",
		"the plugin TOGGLE journal (append-only; must resolve OUTSIDE -store). Needs -"+flagPluginRegistry)
	pluginStoreTitles := flag.Bool(flagPluginStoreTitles, false,
		"let a ticket-matching plugin store ticket TITLES beside ticket ids. NO DEFAULT: unset, ids only, and a "+
			"body carrying a title is refused. Needs -"+flagPluginRegistry)
	workerPlugin := flag.String(flagWorkerPlugin, "",
		"the ONE registered plugin a token minted by -"+flagIssueWorker+" plugin is bound to")
	// 🔴 SCOPE MAIL'S CLIENT LISTENER (S2 of the scope-mail plan): one flag, NO default and no
	// environment spelling — see `clientapi.go` beside this file for why, and for its refusals.
	clientAPIAddr := flag.String(flagClientAPIAddr, "",
		"host:port of the THIRD listener serving the four memo routes, the three transcript read routes and (single-user only) the two transcript search routes to agents' narrowed journal credentials "+
			"(machine tokens only). NO DEFAULT: unset, there is no listener. Needs -control-journal and -db-dsn")
	dsnDefault, dsnErr := databaseDSNDefault(os.Getenv)
	logQueryDefault, logQueryErr := logQueryDSNDefault(os.Getenv)
	logQueryDSN := flag.String(flagLogQueryDSN, logQueryDefault,
		"PostgreSQL connection string for the DEDICATED, SELECT-only role the L2 SQL route (`cairn log query`) runs "+
			"as, on a READ-ONLY PHYSICAL STANDBY of -db-dsn's database. cairn-ui never creates that role: it is "+
			"provisioned once on the PRIMARY by -"+flagProvisionLogQuery+", and cairn-ui only VERIFIES it (and that "+
			"this connection is not -db-dsn's own server) when the route comes up and every minute while it serves; "+
			"any failure is a 503 on that verb alone. NO DEFAULT: unset, there is no SQL route. Single-user instances "+
			"only (prefer $"+EnvUILogQueryDSN+": a flag value is in argv)")
	provisionLogQueryMode := flag.Bool(flagProvisionLogQuery, false,
		"ONE-SHOT OPERATOR MODE: create or repair the query role named by $"+EnvUILogQueryDSN+" (its user and password) and "+
			"its two views for -"+flagWorkerOwner+", through -db-dsn as a SUPERUSER connection to the PRIMARY, then exit. "+
			"A physical standby receives the result by replication")
	logQueryMainRole := flag.String(flagLogQueryMainRole, "",
		"REQUIRED with -"+flagProvisionLogQuery+": the role cairn-ui RUNS AS (the user in its own -db-dsn), granted "+
			"back every function provisioning revokes from PUBLIC. It must OWN schema_migrations (the role that applied "+
			"the schema), or provisioning refuses and names the owner. No default: -db-dsn in that mode is a superuser")
	logQueryAllowShared := flag.Bool(flagLogQueryAllowShared, false,
		"accept a $"+EnvUILogQueryDSN+" that reaches the SAME server as -db-dsn. Without it the SQL verb stays "+
			"UNAVAILABLE (503, logged; cairn-ui otherwise serves): a statement's memory is bounded by nothing, so the "+
			"SQL route belongs on an isolated standby")
	dbDSN := flag.String("db-dsn", dsnDefault,
		"PostgreSQL connection string for the session and invite tables; without one, sessions live in "+
			"-session-file and no invitation can be held (prefer $"+EnvUIDatabase+": a flag value is in argv)")
	// 🔴 THE INSTALLABLE SURFACE (S2 of the mobile plan): three flags, NO defaults, read raw. See
	// `app.go` for why each is shaped the way it is and for the refusals.
	appName := flag.String(flagAppName, os.Getenv(EnvUIAppName),
		"the installed app's name (manifest `name`). NO DEFAULT: unset, the surface is NOT installable and "+
			"/manifest.webmanifest answers 404. It is PUBLIC — served before sign-in — so put nothing in it you "+
			"would not put on the sign-in page. Needs -"+flagAppIconVariant)
	appShortName := flag.String(flagAppShortName, os.Getenv(EnvUIAppShortName),
		fmt.Sprintf("the home-screen label (manifest `short_name`), at most %d characters; omitted when unset",
			ui.AppShortNameMax))
	appIconVariant := flag.String(flagAppIconVariant, os.Getenv(EnvUIAppIconVariant),
		"which committed icon this instance installs with — one of: "+strings.Join(ui.IconVariants(), ", ")+
			". NO DEFAULT, and REQUIRED with -"+flagAppName)
	// The instance LABEL — not the app identity above; see `app.go`.
	instanceName := flag.String(flagInstanceName, os.Getenv(EnvUIInstanceName),
		fmt.Sprintf("this deployment's label, shown first in every page title (`<instance> — <page> · cairn`) "+
			"and beside the wordmark, so two deployments' browser tabs can be told apart. Optional, at most %d "+
			"characters. PUBLIC — the sign-in page renders it. Arms nothing (unlike -%s)",
			ui.InstanceNameMax, flagAppName))
	// ⚠ THERE IS NO `-routes` FLAG HERE, UNLIKE `cairn-server`, AND THE ASYMMETRY IS
	// DELIBERATE. The pod prints its ledger because a Python corpus owns its served
	// contract and cannot read a compiled binary — the printed table is the only way
	// a second instrument can see it. This surface has no corpus and no Python-side
	// gate: `ui.DeclaredRoutes()` derives from the map its dispatcher reads, and
	// `TestTheRouteLedgerMatchesTheDispatchTable` reads it in-process. A flag whose
	// only reader was a flake check printing the same list is a PATH entry with no
	// caller, which this repository refuses elsewhere. It returns with a corpus.
	flag.Parse()

	// 🔴 AFTER `flag.Parse` SO `-h` STILL PRINTS, AND NOT CONDITIONAL ON WHETHER THE FLAG
	// WAS ALSO GIVEN. The policy is about the LINE the operator wrote, not about which
	// value won: a manifest emitting a whitespace journal path is broken whether or not
	// something else supplies a good one, and `flag.Visit` machinery to let a flag rescue
	// it would be a second rule about the same variable.
	if journalErr != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+journalErr.Error())
		os.Exit(exitConfig)
	}
	// The same ruling, one variable along, and for the same reason it is not conditional
	// on whether the flag was also given: the policy is about the LINE the operator wrote.
	if dsnErr != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+dsnErr.Error())
		os.Exit(exitConfig)
	}
	if logQueryErr != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+logQueryErr.Error())
		os.Exit(exitConfig)
	}
	// 🔴 THE PROVISIONING MODE runs here and exits: it needs no journal, no store and no listener.
	if *provisionLogQueryMode {
		ctx, cancel := context.WithTimeout(context.Background(), 2*dbConnectTimeout)
		err := provisionLogQuery(ctx, os.Stdout, *dbDSN, *logQueryDSN, *workerOwner, *logQueryMainRole)
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, "cairn-ui: -"+flagProvisionLogQuery+": "+err.Error()+". Nothing was provisioned "+
				"unless this says otherwise; the connection strings are deliberately not echoed")
			os.Exit(exitConfig)
		}
		os.Exit(0)
	}
	// 🔴 THE CLIENT LISTENER'S FLAG IS JUDGED HERE, BEFORE ANYTHING IS OPENED: what it needs (a journal,
	// a database, an allowlist for a reachable bind) is all on the command line and in the
	// environment, so a refusal that waited for the authority or a database would wait for nothing.
	if err := clientAPIRefusal(*clientAPIAddr, *controlJournal, *dbDSN, trustedProxiesErr()); err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}
	// The app lines are judged here, before anything is opened, because none of them depends on
	// the authority — and a refusal that waited for a database would wait for nothing.
	written := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { written[f.Name] = true })
	appLines := func(flagName, env, value string) appLine {
		return appLine{flag: flagName, env: env, value: value, written: written[flagName] || os.Getenv(env) != ""}
	}
	app, appWarning, err := resolveApp(appLines(flagAppName, EnvUIAppName, *appName),
		appLines(flagAppShortName, EnvUIAppShortName, *appShortName),
		appLines(flagAppIconVariant, EnvUIAppIconVariant, *appIconVariant))
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}
	if appWarning != "" {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+appWarning)
	}
	app.Instance, err = resolveInstance(appLines(flagInstanceName, EnvUIInstanceName, *instanceName))
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}

	// 🔴 THE ARC JOURNAL IS CHECKED BEFORE ANYTHING IS SERVED, WITH THE POD'S OWN FUNCTION. A
	// journal that resolves inside the store root is a refusal to start on BOTH binaries
	// (operator decision Q2): every directory at the store root is a scope to the token-file
	// authority, so a journal "beside the store" would hand its directory to every bare row.
	// `arcs.ResolveJournalPath` is the ONE implementation of "inside" — symlinks resolved, the
	// root itself included — and this surface calls it rather than restating it.
	resolvedArcJournal, err := resolveArcJournal(*store, *arcJournal)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}

	// 🔴 THE CODE-SOURCES JOURNAL (S4 of the scope-refs plan): this surface is its ONLY WRITER, and
	// it is configured by `$CAIRN_SOURCE_JOURNAL` alone — no flag, for the rollback reason the pod's
	// `main` gives. EVERY refusal (a blank value, a path inside the store root, the arc journal's own
	// file) is `codesrc.FromEnv`'s, the variable's ONE reader, so the pod that READS this file and the
	// surface that WRITES it cannot disagree about a value. Unset is the designed OFF state: no
	// Sources block on the scope page, and the edit page says so.
	sourceJournal, sourcesOn, err := codesrc.FromEnv(*store, os.LookupEnv, resolvedArcJournal)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error()+". Refusing to start")
		os.Exit(exitConfig)
	}
	// 🔴 AND NEVER A FILE THIS PROGRAM ALREADY WRITES. `FromEnv` refuses the arc journal; this surface
	// also owns the CONTROL journal and the session table, and one sources record appended to the
	// control journal makes every later `Refresh` and `Append` refuse it (measured by the S4 audit: an
	// authority journal that then needs hand-editing to recover). A deployment that puts the sources file
	// BESIDE the control journal is a one-token typo away from this; one that gives it a dedicated
	// volume (the README's recommendation) is not, and the refusal costs nothing there.
	if sourcesOn {
		if err := refuseASourceJournalThatIsAnotherFile(*store, sourceJournal.Path,
			map[string]string{"-control-journal": *controlJournal, "-session-file": *sessionFile}); err != nil {
			fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error()+". Refusing to start")
			os.Exit(exitConfig)
		}
	}
	sourcesMode := "code sources unconfigured (no $" + codesrc.EnvJournal + ")"
	if sourcesOn {
		sourcesMode = "code sources written to " + sourceJournal.Path
	}

	authority, err := openAuthority(*controlJournal, *store, *tokenFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}

	// Materializing is the caller's first `Refresh` — `NewCache` contacts nothing —
	// so a startup failure is this program's to shout about.
	if err := authority.Refresh(context.Background()); err != nil {
		if errors.Is(err, tokenfile.ErrStoreRootUnreadable) {
			fmt.Fprintf(os.Stderr,
				"cairn-ui: the store root %s cannot be enumerated (%s), so the authority cannot say which "+
					"scopes exist and every page would render empty. Refusing to start; mount the volume and restart\n",
				*store, err.Error())
			os.Exit(exitConfig)
		}
		fmt.Fprintln(os.Stderr, "cairn-ui: authority: "+err.Error())
		os.Exit(exitConfig)
	}

	// 🔴 A DROPPED RECORD IS SAID OUT LOUD OR IT IS A SILENT NARROWING, AND THIS SURFACE
	// FEELS IT FIRST. `control.Replay` skips a `credential-issued` record it cannot use — an
	// unusable digest, a digest another record already carries — and loads the rest of the
	// file rather than refusing the operator's whole control plane. A credential dropped
	// here is a person who cannot sign in, and the refusal below may even fire because the
	// only credential in the journal was the dropped one; without this line that reads as
	// an empty journal. `internal/control` holds no logger by design, so it carries the
	// drops as data and the programs that load a journal render them.
	//
	// 🔴 AT LOAD AND AT EVERY REFRESH, FOR THE REASON `cmd/cairn-server`'s OWN ANNOUNCER
	// STATES: the drop that matters most is the one that appears while the process is
	// already up, and a startup-only render is structurally unable to see it. The announcer
	// says each record ONCE — a standing drop repeated on every tick is noise an operator
	// learns to filter, which is the same outcome as saying nothing.
	announceNewDrops := newDropAnnouncer(*controlJournal, authority.Model,
		func(line string) { fmt.Fprintln(os.Stderr, line) })
	announceNewDrops()

	if err := refuseAnAuthorityNobodyCanSignInTo(authority, *controlJournal); err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}

	// 🔴 THE PRESENCE FLAGS ARE JUDGED HERE, AFTER THE AUTHORITY IS MATERIALIZED, because the
	// owner must be a principal it holds — and BEFORE anything is served. The mint mode exits
	// here: it needs the authority to resolve the owner and nothing after this point.
	presenceFlags := presenceSettings{addr: *presenceAddr, tokens: *presenceTokens, owner: *presenceOwner,
		issue: *issuePresence, host: *presenceHost}
	soleOwner, presenceOn, err := presenceListener(presenceFlags, authority.Model())
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}
	if presenceFlags.issue != "" {
		if err := issuePresenceToken(os.Stdout, os.Stderr, authority.Model(), presenceFlags); err != nil {
			fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
			os.Exit(exitConfig)
		}
		os.Exit(0)
	}
	// The worker flags are judged at the same point and for the same reasons as presence's: the
	// owner must be a principal the authority holds, and the mint mode exits here.
	workerFlags := workerSettings{addr: *workerAddr, tokens: *workerTokens, owner: *workerOwner,
		dir: *transcriptDir, retention: *transcriptRetention, quota: *transcriptQuota, armed: *armCapture,
		singleUser: *singleUser, issue: *issueWorker, host: *workerHost, plugin: *workerPlugin, registry: *pluginRegistry}
	workerConf, workerOn, err := workerListener(workerFlags, authority.Model(), *store)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}
	if workerFlags.issue != "" {
		if err := issueWorkerToken(os.Stdout, os.Stderr, authority.Model(), workerFlags); err != nil {
			fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
			os.Exit(exitConfig)
		}
		os.Exit(0)
	}

	// 🔴 THE PLUGIN REGISTRY AND JOURNAL ARE JUDGED HERE, after the worker flags (they need the
	// listener) and before anything is served. The journal may not be any file this program writes.
	pluginRegistryLoaded, pluginToggleJournal, pluginsOn, err := pluginsConfigured(
		pluginSettings{registry: *pluginRegistry, journal: *pluginJournal, storeTitles: *pluginStoreTitles}, *store, workerOn,
		map[string]string{"-control-journal": *controlJournal, "-session-file": *sessionFile, "-arc-journal": resolvedArcJournal,
			"-" + flagWorkerTokens: *workerTokens, "-" + flagPresenceTokens: *presenceTokens, "-token-file": *tokenFile,
			"$" + codesrc.EnvJournal: sourceJournal.Path})
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}

	machine, err := identity.NewMachineToken(authority)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: identity: "+err.Error())
		os.Exit(exitConfig)
	}

	// 🔴 THE SESSION TABLE IS OPENED BEFORE THE LISTENER, SO A SURFACE THAT CANNOT
	// PERSIST A SESSION DOES NOT COME UP. Discovering it at the first sign-in would
	// mean a pod that passes every health check and refuses every login, which is the
	// shape every startup refusal in this repository exists against.
	//
	// 🔴 AND THE DSN BRANCH IS THE SAME CLAIM ABOUT THE SAME HAZARD, WHICH IS WHY IT IS
	// HERE AND NOT AT THE FIRST REQUEST. `sql.Open` connects to nothing: handed a wrong
	// host, a wrong password or a database that does not exist it returns a
	// usable-looking pool and no error, and every one of those surfaces at the first
	// query — for this program, the first sign-in or the first `GET /invite`. So a
	// deployment whose DSN is wrong would pass `/healthz`, render every page, and refuse
	// every authenticated request with something an operator reads as an auth problem.
	// `pgstore.Open` pings and applies the schema, and this is where its failure is
	// spent.
	var (
		sessions identity.SessionStore
		// 🔴 DECLARED AS THE INTERFACE AND LEFT NIL IN THE FILE BRANCH, NEVER AS A
		// `ui.ControlInviting` VALUE. `ControlInviting` is a struct type, so a variable of
		// that type put into `ui.Config.Inviting` is a NON-NIL interface holding a zero
		// struct — `cfg.Inviting != nil` is then true, the `NoInviteStore` branch is never
		// taken, and every invite read nil-panics on `c.Invites` at the first click. The
		// typed-nil trap, in the one place it would be silent.
		inviting ui.Inviting
		pgDB     *pgstore.DB
	)
	if *dbDSN != "" {
		pgDB, err = openDatabase(*dbDSN)
		if err != nil {
			// ⚠ THE DSN IS NOT INTERPOLATED, HERE OR IN THE WRAPPED ERROR: it carries a
			// password, and a refusal is the single most likely line to be pasted into an
			// issue. The variable NAME is what an operator needs, and it is what they get.
			fmt.Fprintf(os.Stderr,
				"cairn-ui: the database named by $%s (or -db-dsn) could not be opened: %s. "+
					"It holds the session table and the invite table, so this surface would sign "+
					"nobody in and hold no invitation — while answering /healthz and rendering "+
					"every page. Refusing to start; check the connection string, the server and "+
					"the network path, then restart. The connection string is deliberately not "+
					"echoed anywhere in this message\n", EnvUIDatabase, err.Error())
			os.Exit(exitConfig)
		}
		sessions = pgstore.NewSessionStore(pgDB)
		// 🔴 THE SAME `authority` THE CHAIN AUTHENTICATES AGAINST, FOR THE REASON
		// `ControlInviting.Authority`'s own comment gives: an invitation authorised
		// against one model and recorded against another is a page that authorises from a
		// world that no longer exists. This is the third call site handed that value, and
		// all three are the same object on purpose.
		// Both halves from ONE database, through `wireInvitations` — see it for why that is
		// a function rather than two lines here.
		inviting = wireInvitations(authority, pgstore.NewInviteStore(pgDB), pgstore.NewTeamLinkStore(pgDB))
		// 🔴 SAY THAT `-session-file` IS NOW INERT, BECAUSE A MANIFEST CARRYING BOTH IS THE
		// SHAPE THAT ARRIVES. It is announced rather than refused: the flag has a code
		// DEFAULT, so "set" cannot be distinguished from "defaulted" without asking
		// `flag.Visit` and the environment — and this only says anything when the operator
		// actually wrote one of the two. Silence would leave somebody mounting a volume
		// for a file nothing opens.
		if sessionFileWasConfigured() {
			fmt.Fprintf(os.Stderr,
				"cairn-ui: NOTE $%s (or -session-file) is set to %s and is IGNORED: with a "+
					"database configured the session table lives there, not on disk. The path is "+
					"not opened, not created and not read — and the first start with a DSN signs "+
					"every existing browser session out once, because the table moved\n",
				envSessionFile, *sessionFile)
		}
	} else {
		fileSessions, fileErr := identity.OpenFileSessionStore(*sessionFile)
		if fileErr != nil {
			fmt.Fprintf(os.Stderr,
				"cairn-ui: the session table %s cannot be opened (%s), so no browser could sign in. "+
					"Refusing to start; mount a writable volume for it and restart\n", *sessionFile, fileErr.Error())
			os.Exit(exitConfig)
		}
		sessions = fileSessions
	}

	cookie, err := identity.NewCookieSession(sessions, authority)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: identity: "+err.Error())
		os.Exit(exitConfig)
	}

	// 🔴 THE SUPABASE BACKEND, BUILT FROM ITS OWN LEDGER AND FROM THE AUTHORITY THIS WHOLE
	// SURFACE AUTHORISES FROM. `identity.SupabaseBackendFromEnvironment` reads
	// `CAIRN_OIDC_*` (and its deprecated `CAIRN_SUPABASE_*` spellings) through the SAME
	// blank policy `cmd/cairn-server` gets, which is
	// why this program does not read those variables itself: a second reader of that ledger
	// is the duplicated predicate `internal/identity/config.go`'s whole history is about.
	//
	// ⚠ `armed == false` IS A DEPLOYMENT WITH NO PROVIDER AND IS NOT AN ERROR. It is the
	// deployment that exists today — one credential token in a token file — and it keeps
	// working with the GitHub button simply absent from the page.
	supabase, supabaseArmed, err := identity.SupabaseBackendFromEnvironment(envalias.Environ(), authority)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: identity: "+err.Error())
		os.Exit(exitConfig)
	}

	// 🔴 `ui.AuthBackends`, NOT `identity.FromEnvironment`. The environment builder
	// arms the trusted-header backend when an operator declares the deployment
	// proxy-fronted, and this surface must not have that backend at any setting —
	// see `internal/ui/auth.go` for why a browser endpoint cannot carry that trade.
	// The chain's membership is pinned by `TestTheUIChainHasNoTrustedHeaderMember`
	// rather than by this call site.
	chain, err := ui.AuthBackends(machine, supabase, cookie)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: identity: "+err.Error())
		os.Exit(exitConfig)
	}

	// 🔴 THE SIGN-IN FLOW IS A SEPARATE OBJECT FROM THE BACKEND AND IT IS BUILT SECOND,
	// BECAUSE IT BORROWS THE BACKEND. `internal/identity`'s own comment says why they are
	// two types: the backend verifies locally on every request and makes no network call,
	// while the flow makes one per sign-in. A deployment may therefore have the backend
	// (a bearer JWT authenticates) and NOT the flow (no redirect URL, so no button).
	oauth, oauthErr := providerSignIn(supabase, supabaseArmed)
	if oauthErr != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+oauthErr.Error())
		os.Exit(exitConfig)
	}

	// 🔴 THE CLIENT-IDENTITY PAIR, AND THE REFUSAL IS DERIVED FROM THE BIND ADDRESS RATHER
	// THAN FROM A FLAG. `POST /sign-in` had no throttle and no attribution; this wires the
	// same `internal/netid` the pod uses. The allowlist is REQUIRED whenever this surface
	// is reachable by anybody but the local host, because `netid.ClientIPHeader` is
	// forgeable by every peer outside it — so a lockout without an allowlist behind a proxy
	// buckets the whole internet under the proxy's own address, and one abuser locks out
	// everybody.
	//
	// 🔴 WHY THE BIND ADDRESS AND NOT A FLAG: an operator cannot forget to set it, and it
	// cannot disagree with reality. A loopback listener has no peers but this machine, and a
	// local process that could forge the header already has the token file. Anything else —
	// including the `0.0.0.0` DEFAULT — is reachable, so it refuses. An `--insecure` style
	// flag was not added: `claude/RULES.md`'s objection to an unclearable gate does not
	// apply, because setting the variable IS the clearing and it is one line of a manifest.
	trustedProxies, proxyErr := netid.LoadTrustedProxies(envalias.Environ())
	if bindIsReachable(*host) {
		if proxyErr != nil {
			fmt.Fprintf(os.Stderr,
				"cairn-ui: refusing to serve on %s: %v\n", *host, proxyErr)
			fmt.Fprintf(os.Stderr,
				"cairn-ui: this surface is reachable from outside this machine, so the %s "+
					"header cannot be trusted from an unlisted peer and a sign-in lockout "+
					"would have exactly one bucket for every caller behind your proxy. Set "+
					"$%s, or bind to a loopback address for a local run.\n",
				netid.ClientIPHeader, netid.EnvTrustedProxies)
			os.Exit(exitConfig)
		}
	} else if proxyErr != nil {
		// 🔴 A PASS BY ABSENCE, AND IT SAYS SO — the same reasoning the leak gate's
		// `PASS BY ABSENCE` note is built on. Silence here would be indistinguishable from
		// a configured allowlist.
		fmt.Fprintf(os.Stderr,
			"cairn-ui: no $%s, and this is a loopback bind (%s) — the sign-in limiter will "+
				"key on the local peer, which is ONE bucket. That is fine for a hand-run "+
				"bring-up and wrong anywhere else; it is not a configured allowlist.\n",
			netid.EnvTrustedProxies, *host)
	}

	maxFailures, window, lockout, limErr := netid.LimiterSettings(envalias.Environ())
	if limErr != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+limErr.Error())
		os.Exit(exitConfig)
	}
	limiter := netid.NewRateLimiter(maxFailures, window, lockout)

	// 🔴 THE PRESENCE AGENT LISTENER, BOUND HERE SO A CONFIGURATION THAT CANNOT WORK IS A REFUSAL
	// TO START rather than a goroutine that dies after the browser surface is already serving. Its
	// bind gets its OWN reachability verdict, its limiter its OWN buckets, and its token file is
	// read strictly once now. ⚠ What the FILE SAYS (a malformed row, a row for another owner) is
	// answered differently from a bad FLAG — see the switch below.
	presenceMode := "presence off (no -" + flagPresenceAddr + ")"
	var agentServer *http.Server
	var agentListener net.Listener
	var browserPresence *presence.Service
	if presenceOn {
		if err := presenceBindRefusal(*presenceAddr, proxyErr); err != nil {
			fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
			os.Exit(exitConfig)
		}
		// 🔴 ONE SERVICE, WRITTEN BY THE AGENT LISTENER AND READ BY THE BROWSER (S4's badges) — it is
		// handed to `ui.Config.Presence` below ONLY when the listener actually starts, so a token
		// file refused at startup leaves the browser rendering exactly as with presence off rather
		// than reading a store nothing can ever write.
		service := &presence.Service{Store: &presence.Store{}, Queue: &presence.Queue{}}
		agent, rows, err := presence.NewAgent(presence.AgentConfig{
			TokenFile: *presenceTokens, Owner: soleOwner, Service: service,
			Limiter: netid.NewRateLimiter(maxFailures, window, lockout), TrustedProxies: trustedProxies,
			Log: func(line string) { fmt.Fprintln(os.Stderr, "cairn-ui: "+line) },
		})
		switch {
		case errors.Is(err, presence.ErrTokenFileContent):
			// 🔴 WHAT THE FILE SAYS IS NOT A REASON TO TAKE THE BROWSER SURFACE DOWN FOR EVERY USER.
			// A malformed row or a row for another owner leaves the AGENT LISTENER unstarted
			// (decision 15: the listener refuses to start) and everything else serving; the line
			// names the file line and never a token. Correct the file and restart to arm presence.
			// A FLAG misconfiguration — above, and an unreadable path below — still refuses the
			// process: that is a deployment configured wrong, not a row.
			fmt.Fprintln(os.Stderr, "cairn-ui: WARNING the presence agent listener is NOT started: "+err.Error()+
				". The browser surface serves without it; correct the file and restart")
			presenceMode = "presence agent NOT started (token file refused at startup)"
		case err != nil:
			fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error()+". Refusing to start")
			os.Exit(exitConfig)
		default:
			agentListener, err = net.Listen("tcp", *presenceAddr)
			if err != nil {
				fmt.Fprintln(os.Stderr, "cairn-ui: the presence agent listener cannot bind: "+err.Error()+". Refusing to start")
				os.Exit(exitConfig)
			}
			agentServer = &http.Server{Handler: agent, ReadHeaderTimeout: 10 * time.Second}
			browserPresence = service
			presenceMode = fmt.Sprintf("presence agent on %s (sole owner %s, %d token row(s), %d route(s))",
				agentListener.Addr(), soleOwner, len(rows), len(presence.AgentRoutes()))
		}
	}

	// 🔴 THE WORKER LISTENER (S3), bound here for presence's reason: a configuration that cannot work
	// is a refusal to start, not a goroutine that dies after the browser surface is serving. What the
	// token FILE says is answered as presence answers it — the listener stays down and the browser
	// serves. The ARMING is separate and defaults off (O16): a started listener refuses every upload
	// 503 until `-arm-transcript-capture` is set.
	workerModeLine := "worker listener off (no -" + flagWorkerAddr + "), transcript capture DISARMED"
	var workerServer *http.Server
	var workerNet net.Listener
	var transcripts *archive.Archive
	var pluginService *plugins.Service
	// The L2 search index and its indexer (nil without a database) — see `transcriptIndexer`.
	var logIndexer *transcript.Indexer
	var logIndex transcript.Index
	if workerOn {
		if err := workerBindRefusal(*workerAddr, proxyErr); err != nil {
			fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
			os.Exit(exitConfig)
		}
		// AP1: cairn-ui's OWN state may not live in the transcript directory — checked against the
		// paths this process WILL write, before the store's open checks what is already there.
		statePaths := []statePath{{"-control-journal", *controlJournal}, {"-arc-journal", resolvedArcJournal},
			{"-token-file", *tokenFile}, {"-" + flagWorkerTokens, *workerTokens}, {"-" + flagPresenceTokens, *presenceTokens}}
		if pgDB == nil {
			statePaths = append(statePaths, statePath{"-session-file", *sessionFile})
		}
		// The code-sources journal (scope refs S4) is a file this surface WRITES, set by the
		// environment alone — a seam with AP1 that arrived after it was closed.
		if sourcesOn {
			statePaths = append(statePaths, statePath{"$" + codesrc.EnvJournal, sourceJournal.Path})
		}
		// The plugin toggle journal (S5): another file this surface WRITES.
		if pluginsOn {
			statePaths = append(statePaths, statePath{"-" + flagPluginJournal, pluginToggleJournal.Path})
		}
		if err := stateInsideTranscriptDir(workerConf.dir, statePaths); err != nil {
			fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error()+". Refusing to start")
			os.Exit(exitConfig)
		}
		logIndexer, logIndex = transcriptIndexer(pgDB, func(line string) { fmt.Fprintln(os.Stderr, "cairn-ui: "+line) })
		transcripts, err = openTranscriptArchive(workerConf, logIndexer)
		if err != nil {
			fmt.Fprintln(os.Stderr, "cairn-ui: the transcript store cannot be opened: "+err.Error()+". Refusing to start")
			os.Exit(exitConfig)
		}
		// 🔴 ONE SERVICE FOR THE PLUGIN API AND THE BROWSER'S TOGGLES — the same registry, the same
		// journal, the same transcript read side and the same arc journal, so the fold a plugin is
		// answered by is the fold a toggle form describes.
		if pluginsOn {
			pluginService = newPluginService(pluginRegistryLoaded, pluginToggleJournal,
				transcript.NewStore(transcripts, *store), resolvedArcJournal, authority, *pluginStoreTitles)
		}
		handler, rows, err := worker.New(worker.Config{
			TokenFile: *workerTokens, Owner: workerConf.owner, OwnerHeld: ownerStillHeld(authority, workerConf.owner),
			Archive: transcripts, Armed: workerFlags.armed, Plugins: pluginService,
			Limiter: netid.NewRateLimiter(maxFailures, window, lockout), TrustedProxies: trustedProxies,
			Log: func(line string) { fmt.Fprintln(os.Stderr, "cairn-ui: "+line) },
		})
		switch {
		case errors.Is(err, worker.ErrTokenFileContent):
			fmt.Fprintln(os.Stderr, "cairn-ui: WARNING the worker listener is NOT started: "+err.Error()+
				". The browser surface serves without it; correct the file and restart")
			workerModeLine = "worker listener NOT started (token file refused at startup), transcript capture DISARMED"
		case err != nil:
			fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error()+". Refusing to start")
			os.Exit(exitConfig)
		default:
			workerNet, err = net.Listen("tcp", *workerAddr)
			if err != nil {
				fmt.Fprintln(os.Stderr, "cairn-ui: the worker listener cannot bind: "+err.Error()+". Refusing to start")
				os.Exit(exitConfig)
			}
			workerServer = &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
			workerModeLine = workerMode(workerNet.Addr().String(), workerConf.owner, len(rows), workerConf.dir, workerFlags.armed)
			if workerFlags.armed {
				fmt.Fprintln(os.Stderr, armedWarning)
			}
		}
	}

	// The plugins clause rides on the worker listener's, whose API it is.
	if pluginsOn {
		workerModeLine += ", " + pluginMode(pluginRegistryLoaded, pluginToggleJournal, *pluginStoreTitles)
	}

	// 🔴 THE CLIENT LISTENER (S2 of the scope-mail plan), bound here for presence's reason: a
	// configuration that cannot work is a refusal to start. Its flags were judged before anything
	// was opened; what is left is the store, the handler and the bind. The authenticator is the SAME
	// `machine` the browser chain holds — the one machine-token backend over the one journal
	// authority — and `clientapi.Config.Auth`'s type admits nothing else.
	// 🔴 THE TRANSCRIPT READ SIDE (S4 of the transcripts plan) EXISTS ONLY WHERE THE STORE WAS OPENED —
	// which takes all six worker flags, `-transcript-dir` among them. Built here, once, because TWO
	// listeners read through it: the browser surface (the session page, the raw-record row and the agent
	// read rows) and the client listener (the agent read rows, transcripts S8). NIL without an archive —
	// never a Store over a nil archive — so the section never renders and every read row answers its
	// one miss, and a deployment without `-transcript-dir` serves what it served before. It reads the
	// SAME `*store` the browse pages read, because one write input to a session's visibility set is a
	// walk of that store's trailers (the other, trailer-independent one is the client write ledger the
	// session uploads — `transcript.Written`). Reading does NOT depend on `-arm-transcript-capture`: disarming
	// stops uploads, it does not hide what is stored.
	//
	// 🔴 ITS READ POLICY IS `-transcript-single-user` (off by default, multi-user): with it, the owner's
	// narrowed credentials read every session the owner uploaded, on BOTH listeners — both read
	// through this one Store. Listing, plugin opt-out and deletion ask the ownership arm and do not
	// change. (The plugin service's Store above asks no viewer predicate, so the policy is moot there.)
	var transcriptReads *transcript.Store
	if transcripts != nil {
		var clause string
		transcriptReads, clause = transcriptReadSide(transcripts, *store, workerFlags.singleUser, logIndex)
		workerModeLine += clause
	}
	// 🔴 THE L2 SQL ROUTE (Phase 2 of the v1 event-log plan): with a query-role DSN on a single-user
	// instance it is a GATE that verifies the role in the background and serves only once it does; any
	// failure disables the SQL verb, never this surface. Only a DSN that cannot parse refuses to start
	// (`logquery.go`).
	logQueryLog := func(line string) { fmt.Fprintln(os.Stderr, "cairn-ui: "+line) }
	logQuery, logQueryClause, err := logQuerySetup(*logQueryDSN, pgDB, transcriptReads, workerConf.owner,
		*logQueryAllowShared, logQueryLog)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error()+". Refusing to start; the connection string is deliberately not echoed")
		os.Exit(exitConfig)
	}
	workerModeLine += logQueryClause
	if logQuery != nil {
		transcriptReads = transcriptReads.WithQuerier(logQuery)
	}

	clientAPIModeLine := "client API off (no -" + flagClientAPIAddr + ")"
	var clientAPIServer *http.Server
	var clientAPINet net.Listener
	if *clientAPIAddr != "" {
		clientAPIServer, clientAPINet, clientAPIModeLine, err = openClientAPI(*clientAPIAddr, machine, authority, pgDB,
			netid.NewRateLimiter(maxFailures, window, lockout), trustedProxies, transcriptReads)
		if err != nil {
			fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error()+". Refusing to start")
			os.Exit(exitConfig)
		}
	}

	// 🔴 THE CONFIG IS A NAMED VALUE RATHER THAN AN INLINE LITERAL, AND THE REASON IS THE
	// STARTUP LINE BELOW. That line reports where the mutable state is, and it has to
	// report what the SERVER WAS GIVEN — not what this program computed and might have
	// forgotten to pass. Measured as a gap before this hoist: deleting `Inviting: inviting`
	// from the literal compiles, serves, and leaves the surface announcing
	// `invitations in postgres` while every `/invite` page says the deployment holds none,
	// with the Postgres tier's own case green. Reading the field back off `cfg` is what
	// makes that mutant a red test. ⚠ The same argument applies to `Sessions`, which is
	// why both halves of the line read `cfg` and neither reads the local.
	// 🔴 THE BROWSER'S MEMO STORE (S5 of the scope-mail plan): the SAME database and the SAME
	// `authority`, and only with a control journal — see `wireBrowserMemos`.
	browserMemoStore, err := wireBrowserMemos(pgDB, *controlJournal, authority)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error()+". Refusing to start")
		os.Exit(exitConfig)
	}

	cfg := ui.Config{
		Auth: chain,
		// ⚠ THE SAME `authority` THE MACHINE-TOKEN BACKEND HOLDS, WHICH IS THE POINT.
		// The sign-in form resolves its credential through the same projection every
		// request is authenticated against; a second authority here would be a second
		// answer to "is this token real", and the first thing two answers lose is
		// agreement about a revocation.
		Credentials: authority,
		// 🔴 `envalias.OSValue`, NOT `os.Getenv`, SO THE REF-BASE NAMES GO THROUGH THE ONE
		// RESOLVER. These names have no deprecated spelling, so it returns plain
		// single-name behaviour — which is exactly what `envalias.OldName`'s own comment
		// promises for a name that was never renamed, and is why a bare `os.Getenv` here
		// would be a second lookup path for no benefit.
		Source: ui.StoreSource{Root: *store, RefBase: envalias.OSValue, ArcJournal: resolvedArcJournal},
		// 🔴 THE SAME `authority` AGAIN, FOR THE SAME REASON THE LINE ABOVE GIVES. The
		// share flow renders "who has access to this" and the chain decides "may this caller
		// see it"; two caches would let the page make a claim about a world the
		// request was never authorised against.
		Sharing: ui.ControlSharing{Authority: authority},
		// nil when no database is configured, which is a legitimate deployment and is why
		// this field is the second one on `ui.Config` that may be nil. The invite rows stay
		// in the ledger either way and say `ui.NoInviteStore` — see its own comment for why
		// the READ answers 200 there and the WRITES 501.
		Inviting: inviting,
		Sessions: sessions,
		// nil unless the agent listener started above: the browser's badges read the SAME store the
		// listener writes, through `presence.Store.For` alone (`internal/ui/presence.go`).
		Presence: browserPresence,
		// nil unless both a database and a control journal are configured (`wireBrowserMemos`).
		Memos: browserMemoStore,
		// The zero value when `$CAIRN_SOURCE_JOURNAL` is unset — the designed off state.
		SourceJournal: sourceJournal,
		TTL:           *sessionTTL,
		// nil when no provider is configured, which is a legitimate deployment and is why
		// this field is the one on `ui.Config` that may be nil. See its own comment.
		OAuth: oauth,
		// 🔴 THE READINESS SIGNAL, AND IT IS A CLOSURE SO IT IS ASKED PER REQUEST RATHER
		// THAN SAMPLED HERE. `KeyStatus().Fetched` is false until a JWKS fetch has
		// succeeded at least once, which is exactly "a Supabase token could not be verified
		// even if somebody presented one". Sampling it at construction would pin the answer
		// to the instant before the first fetch and leave the button shut until a restart.
		OAuthReady: func() bool {
			if supabase == nil {
				return false
			}
			return supabase.KeyStatus().Fetched
		},
		// Both from the block above. A nil limiter would be an unbounded sign-in, which is
		// the defect; there is no path here that produces one.
		TrustedProxies: trustedProxies,
		Limiter:        limiter,
		// One clock for the server and the store. `FileSessionStore.Now` is left nil,
		// which means `time.Now().UTC()`, and `ui.Config.Now` defaults to the same
		// thing — so they agree by both taking the default rather than by one being
		// handed the other's.
		Log: os.Stderr,
		// The zero value when `-app-name` is unset, which is the unarmed surface; `Instance` is
		// `-instance-name`'s, set whether or not the app is armed.
		App: app,
	}
	// The transcript read side built above, NIL without an archive (see there).
	cfg.Transcripts = transcriptReads
	// 🔴 THE TOGGLES' BROWSER HALF EXISTS ONLY WHERE THE PLUGIN API DOES — the same service object.
	// nil renders no toggle form and answers every toggle POST with `ui.NoPluginRegistry`.
	if pluginService != nil {
		cfg.Plugins = pluginService
	}
	srv, err := ui.New(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(exitConfig)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if supabase != nil {
		// 🔴 A FAILED FIRST FETCH IS LOUD AND NOT FATAL, AND THAT IS WHERE THIS SURFACE
		// DELIBERATELY DIVERGES FROM `cmd/cairn-server`. The pod exits: it has ONE way in, so
		// refusing to start and refusing every request are the same outcome, and the loud one
		// is better. THIS BINARY HAS TWO DOORS, and the entire stated reason the credential
		// form is kept is that it works when the identity provider does not.
		//
		// 🔴 WHAT EXITING HERE WOULD ACTUALLY COST, WHICH IS WHY IT WAS CHANGED: a GoTrue
		// that is restarting while this pod is rescheduled would produce CrashLoopBackOff —
		// the entries page, the share flow, the credential form and every already-issued
		// cookie session all unservable, because a door nobody was using could not reach its
		// key set. Two places in this tree promised the opposite in as many words
		// (`internal/ui/README.md`, and the comment that stood here), and both were right
		// about LATER fetches and wrong about the first.
		//
		// 🔴 IT IS STILL FAIL-CLOSED FOR AUTHENTICATION. Without keys `Verify` verifies
		// nothing, so no Supabase token authenticates — the backend stays in the chain and
		// refuses every one. What is withheld is the BUTTON: `ui.Config.OAuthReady` below
		// reads `KeyStatus().Fetched`, so the two provider rows answer 503 and the sign-in
		// page renders the credential form alone until a fetch succeeds. The refresh loop
		// keeps trying — on a backoff from `identity.jwksRetryMin` (5s, doubling, capped at
		// the refresh interval) while it has never succeeded, NOT the full interval — and
		// the door re-arms with no restart.
		if err := supabase.RefreshKeys(ctx); err != nil {
			fmt.Fprintf(os.Stderr,
				"cairn-ui: WARNING identity: the OIDC key set could not be loaded at startup (%s). "+
					"No provider session can be verified until a load succeeds, so the %s button is "+
					"WITHHELD and those routes answer 503 — the credential form, the entries page and "+
					"every existing session are UNAFFECTED, which is why this is not a refusal to start. "+
					"The refresh loop keeps trying and the button re-arms by itself\n",
				err.Error(), ui.GitHubLabel)
		}
		go func() {
			// Each failed attempt, and the success that ends a failing run, is a line here —
			// see `identity.KeySet.Run` for why every failure rather than only the first.
			logf := func(line string) { fmt.Fprintln(os.Stderr, "cairn-ui: "+line) }
			if err := supabase.RunKeyRefresh(ctx, logf); err != nil {
				fmt.Fprintln(os.Stderr, "cairn-ui: identity: the JWKS refresh loop stopped: "+err.Error())
			}
		}()
	}

	go func() {
		ticker := time.NewTicker(refreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// A refresh failure keeps the last-known-good model — that is
				// `control.Cache`'s documented behaviour and the reason an authority
				// outage is not a total read outage. It is logged so the operator has
				// a signal other than silence.
				if err := authority.Refresh(ctx); err != nil {
					fmt.Fprintln(os.Stderr, "cairn-ui: authority refresh failed, serving last-known-good: "+err.Error())
					continue
				}
				// A refresh that SUCCEEDED can still have dropped a record — a
				// `credential-issued` line somebody appended by hand since the last
				// read — and that is the case the startup render above cannot see.
				announceNewDrops()
			}
		}
	}()

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	listener := &http.Server{
		Addr:    addr,
		Handler: srv,
		// A browser client that opens a connection and sends nothing must not hold a
		// slot open. The pod's own listener takes the same position.
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = listener.Shutdown(shutdown)
	}()

	// 🔴 THE LINE SAYS WHETHER A SHARE CAN BE RECORDED, BECAUSE THE ANSWER IS DECIDED
	// AT STARTUP AND DISCOVERED AT THE FIRST CLICK OTHERWISE. A surface that serves
	// every page and refuses every write is exactly the shape every other startup
	// refusal in this program exists against; this one is a legitimate configuration
	// rather than an error, so it is ANNOUNCED instead of refused.
	sharingMode := "read-only (no -control-journal: no share can be recorded)"
	if *controlJournal != "" {
		sharingMode = "writable (control journal " + *controlJournal + ")"
	}
	// 🔴 THE LINE SAYS WHETHER THE PROVIDER BUTTON IS THERE, FOR THE SAME REASON IT SAYS
	// WHETHER A SHARE CAN BE RECORDED: the answer is decided at startup and discovered at
	// the first click otherwise. The three states are `providerSignIn`'s three, and the
	// middle one is the one worth naming out loud — a deployment whose Supabase variables
	// are set and whose redirect URL is not gets JWT authentication and NO button, which
	// reads as a broken sign-in page if nothing says so.
	signInMode := "credential form only (no $" + EnvSupabaseRedirectURL + ": no " + ui.GitHubLabel + " button)"
	switch {
	case oauth != nil:
		signInMode = "credential form and " + ui.GitHubLabel + " (callback " + oauth.RedirectURL() + ")"
	case supabaseArmed:
		signInMode = "credential form, plus bearer-JWT authentication but no " + ui.GitHubLabel +
			" button (no $" + EnvSupabaseRedirectURL + ")"
	}
	// 🔴 AND IT SAYS WHERE THE MUTABLE STATE IS, FOR THE THIRD TIME FOR THE SAME REASON:
	// a deployment that meant to configure a database and did not gets a surface whose
	// invite rows all say `NoInviteStore` and whose sessions are on a disk somebody is
	// about to reschedule away from. Both are answers decided at startup and discovered
	// at the first click otherwise. The sentence names the FILE in the file branch because
	// that path is the thing an operator has to have mounted; it names no DSN in the other
	// branch, because a DSN carries a password and this line goes to a log.
	// 🔴 BOTH HALVES ARE READ OFF THE WIRED OBJECTS AND NEITHER RE-SPELLS `*dbDSN != ""`,
	// WHICH IS WHAT MAKES THIS LINE A GUARD RATHER THAN A CAPTION. A caption derived from
	// the flag says `postgres` whenever the flag is set — including when the branch that
	// was supposed to act on it did not, which is the defect an announcement exists to
	// surface. Two of those are live hazards here and both are SILENT: an `inviting`
	// declared as `ui.ControlInviting` instead of the interface is a non-nil interface
	// holding a zero struct, so the invite rows leave the `NoInviteStore` branch and
	// nil-panic at the first click; and a DSN branch that built the invite store but left
	// `sessions` on the file store would serve, with the announced move never having
	// happened. Asking the objects catches both — the type assertion is deliberate. ⚠ It said
	// "and is the only one in this program"; the arcs half of this line below is a second, made
	// for the same reason.
	sessionsIn := "sessions in " + *sessionFile
	if _, onPostgres := cfg.Sessions.(*pgstore.SessionStore); onPostgres {
		sessionsIn = "sessions in postgres"
	}
	invitesIn := "NO invitation store (no $" + EnvUIDatabase +
		": /invite and /team render a notice and their writes answer 501)"
	if cfg.Inviting != nil {
		invitesIn = "invitations in postgres"
	}
	// Read off the wired object for the reason this whole line is: a caption from the flag
	// would announce team links on a deployment whose branch never built them.
	if cfg.Inviting != nil && cfg.Inviting.TeamLinks() != nil {
		invitesIn += ", team links in postgres"
	}
	stateMode := sessionsIn + ", " + invitesIn + ", " + memoMode(cfg.Memos)
	// 🔴 AND WHETHER ARCS CAN BE SHOWN, read off the wired SOURCE for the reason the two halves
	// above read `cfg`: a caption derived from the flag would say "journal" for a source that was
	// never handed one.
	arcsMode := "arcs unconfigured (no -arc-journal / $" + arcs.EnvJournal + ": the arcs card says so)"
	if src, ok := cfg.Source.(ui.StoreSource); ok && src.ArcJournal != "" {
		arcsMode = "arcs read-only from " + src.ArcJournal
	}
	if agentServer != nil {
		go func() {
			<-ctx.Done()
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = agentServer.Shutdown(shutdown)
		}()
		go func() {
			if err := agentServer.Serve(agentListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, "cairn-ui: the presence agent listener stopped: "+err.Error())
				os.Exit(1)
			}
		}()
	}
	if workerServer != nil {
		go func() {
			<-ctx.Done()
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = workerServer.Shutdown(shutdown)
		}()
		go func() {
			if err := workerServer.Serve(workerNet); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, "cairn-ui: the worker listener stopped: "+err.Error())
				os.Exit(1)
			}
		}()
		go runRetentionSweep(ctx.Done(), transcripts, func(line string) { fmt.Fprintln(os.Stderr, line) })
	}
	// 🔴 THE L2 INDEXER RUNS ONLY WHERE THE SEARCH ROUTES EXIST (`LogEnabled`: single-user, a
	// database, a transcript store). Its backfill is a goroutine of its own — the listeners serve
	// throughout, and an upload to a root waits on it for one bounded batch at most.
	if logIndexer != nil && transcriptReads.LogEnabled() {
		go logIndexer.Run(ctx, transcriptReads)
	}
	if logQuery != nil {
		go logQuery.run(ctx)
	}
	if clientAPIServer != nil {
		go func() {
			<-ctx.Done()
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = clientAPIServer.Shutdown(shutdown)
		}()
		go func() {
			if err := clientAPIServer.Serve(clientAPINet); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, "cairn-ui: the client API listener stopped: "+err.Error())
				os.Exit(1)
			}
		}()
	}
	// 🔴 THE PORT IS BOUND BEFORE THE LINE THAT SAYS "serving", AND THE LINE NAMES THE PORT
	// THAT WAS BOUND. It used to be printed first and `ListenAndServe` bound afterwards, so the
	// line was a claim the process had not yet made true: a reader that took it as "the port is
	// mine" raced the bind, and — with the port picked by somebody else and briefly free — could
	// read ANOTHER process's answer on it as this one's. That shipped as a red publish twice: a
	// probe answered connection-refused, and then a probe read a parallel store server's plain
	// `unauthorized` as the sign-in page. Bound first, the line cannot appear unless the port is
	// held, and a lost bind is this process's own exit-1 refusal rather than a stranger's body.
	// The host is the CONFIGURED spelling, never `Addr()`'s (a wildcard bind reports `[::]`), so
	// for any non-zero port the line is byte-identical to what it was; only `-port 0` changes,
	// from the meaningless `:0` to the port the kernel chose — which is what lets a test bind
	// `-port 0` and read its address off this line instead of guessing a free one.
	bound, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(1)
	}
	boundAddr := net.JoinHostPort(*host, strconv.Itoa(bound.Addr().(*net.TCPAddr).Port))
	fmt.Fprintf(os.Stderr, "cairn-ui: serving %d route(s) on %s, store %s, sharing %s, sign-in %s, state %s, %s, %s, %s, %s, %s, %s, %s\n",
		len(ui.DeclaredRoutes()), boundAddr, *store, sharingMode, signInMode, stateMode, arcsMode, sourcesMode, presenceMode, appMode(cfg.App),
		instanceMode(cfg.App), workerModeLine, clientAPIModeLine)
	if err := listener.Serve(bound); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+err.Error())
		os.Exit(1)
	}
}

// `envOr`, `envDuration` and `envInt` resolve through `internal/envalias`, so a name
// passed to one is the CURRENT spelling and its deprecated alias is found for free.
// `CAIRN_UI_*` has no alias and resolves as itself — `envalias.Value` gives plain
// single-name behaviour for a name that was never renamed, which is why no call site has
// to know which kind it holds.
//
// 🔴 `controlJournalDefault`, BELOW, IS THE ONE READER THAT DOES NOT, AND THE EXCEPTION IS
// NAMED HERE RATHER THAN LEFT TO BE FOUND AT ITS DEFINITION. All three readers above
// inherit `envalias.blank` — `TrimSpace(v) == ""` — so for every name they read, a
// whitespace-only value is indistinguishable from an unset one and silently takes the code
// default. For a listen address or a TTL that is the existing, accepted ruling. For the
// control journal it is the difference between a surface that refuses to start and one
// that starts on an authority conferring `admin` on nobody, so that name is read raw.
func envOr(name, fallback string) string {
	return envalias.OSValueOr(name, fallback)
}

// resolveArcJournal is `-arc-journal`'s startup check: "" (unset) is the designed OFF state and is
// returned as "", a value that reduces to nothing is refused, and anything else must pass
// `arcs.ResolveJournalPath` — the pod's own check, so "outside the store tree" is ONE rule on both
// binaries. The resolved path is what the source reads from then on.
//
// ⚠ THE BLANK POLICY IS THE POD'S, INCLUDING ITS LIMIT, AND THAT IS STATED RATHER THAN FIXED HERE.
// The default comes through `envOr`, which reads a whitespace-only `$CAIRN_ARC_JOURNAL` as UNSET, so
// only a whitespace FLAG value reaches the refusal below; a whitespace variable yields the off state.
// `cmd/cairn-server` behaves identically (measured by reading both), and the off state is rendered
// honestly on every page rather than switching an authority — the reason `-control-journal` is read
// raw does not transfer. Changing it is one decision for both binaries, not a UI-only divergence.
func resolveArcJournal(storeRoot, journal string) (string, error) {
	if journal == "" {
		return "", nil
	}
	if identity.ValueReducesToNothing(journal) {
		return "", fmt.Errorf("-arc-journal / $%s is set to a value that reduces to nothing. "+
			"Refusing to start rather than reading it as unset; set a path or remove the line", arcs.EnvJournal)
	}
	resolved, err := arcs.ResolveJournalPath(storeRoot, journal)
	if err != nil {
		return "", fmt.Errorf("%s. Refusing to start", err.Error())
	}
	return resolved, nil
}

// controlJournalDefault is the `-control-journal` flag's default, and the ONE place this
// surface's journal line meets the blank policy.
//
// 🔴 IT IS THE SAME RULING `cmd/cairn-server`'s `controlJournalPath` MAKES FOR THE POD'S
// OWN `CAIRN_CONTROL_JOURNAL`, AND IT IS THE SAME PREDICATE RATHER THAN A SECOND
// SPELLING. Absent, and present-with-the-EMPTY-string, are both "not set" — a manifest
// that emits every variable with an empty default is a common shape. A value that
// REDUCES TO NOTHING is a line the operator wrote and this program would discard, so it
// is refused. `identity.ValueReducesToNothing` is the test rather than a fresh
// `strings.TrimSpace`: 32 zero-width runes are not whitespace and `TrimSpace` calls them
// content, which has already cost this repository a live bypass at a different setting.
//
// 🔴 WHAT A WHITESPACE LINE BOUGHT BEFORE THIS FUNCTION EXISTED, MEASURED ON TWO BUILT
// BINARIES OVER ONE WORLD: `CAIRN_UI_CONTROL_JOURNAL='   '` with no flag exited **78**
// naming the journal at `1659663` and **served** at `68cf955`, announcing
// `sharing read-only (no -control-journal: no share can be recorded)`. That is the
// token-file projection, which grants `admin` to NOBODY — so every scope page answers
// 404, no share can be recorded, and `/healthz` stays 200. The regression arrived in a
// MERGE: the branch that converted `envOr` to `envalias.OSValueOr` had no
// `-control-journal`, and the branch that added `-control-journal` had no `envalias`, so
// neither side's tests could see it.
//
// 🔴 IT READS `os.Getenv` RATHER THAN `envalias`, AND THAT IS THE POINT RATHER THAN AN
// OVERSIGHT. `envalias.ValueFrom` treats a blank value as absent — that IS the defect
// here — so resolving through it would hand this function a `""` it cannot distinguish
// from an unset variable. `TestTheControlJournalVariableIsNotInTheAliasLedger` is what
// keeps the raw read from silently losing a deprecated spelling: this name has none, and
// the day it gains one that test goes red rather than this function going quiet.
//
// ⚠ A NON-BLANK VALUE IS RETURNED RAW, NOT TRIMMED, WHICH IS NARROWER THAN THE POD'S
// READER AND DELIBERATELY SO. `controlJournalPath` returns `TrimSpace(raw)`; trimming
// here would make `CAIRN_UI_CONTROL_JOURNAL="  /data/j  "` open a journal where
// `-control-journal "  /data/j  "` is refused by `openAuthority`'s `Stat`. The whole
// finding this function closes is a value that behaves differently by ARRIVAL PATH, so
// the fix does not open a second one. Measured at `68cf955`: both spellings of that value
// exit 78, and they still do.
func controlJournalDefault(get func(string) string) (string, error) {
	raw := get(EnvUIControlJournal)
	if raw == "" {
		return "", nil
	}
	if identity.ValueReducesToNothing(raw) {
		return "", fmt.Errorf(
			"%s=%q reduces to nothing, so this surface would read it as UNSET and fall back to the "+
				"token-file projection, which confers `admin` on nobody: every scope page would "+
				"answer 404 and no share could be recorded, while /healthz answered 200 and the "+
				"index still rendered. That is a surface that looks healthy and serves nobody. "+
				"Refusing to start; give it a path or delete the line",
			EnvUIControlJournal, raw)
	}
	return raw, nil
}

// rawEnvNames is the LEDGER of every variable this program reads with `os.Getenv`
// instead of through `internal/envalias`, and it is a declared set rather than a
// convention.
//
// 🔴 READING RAW IS WHAT MAKES THE BLANK POLICY POSSIBLE AND IT COSTS ALIAS RESOLUTION.
// `envalias.ValueFrom` treats a blank value as absent — which IS the defect these
// readers exist to refuse — so none can go through it. The price is that a DEPRECATED
// spelling of any of them would go unread, silently. None has one. (Two names until the
// mobile plan's S2 added the three `-app-*` variables, whose blank policy is `app.go`'s, as is
// `-instance-name`'s, added after them.)
// `TestTheRawReadVariablesAreNotInTheAliasLedger` walks THIS SLICE against
// `envalias.Ledger`, so the day somebody adds an alias for either, a gate goes red rather
// than a reader going half-blind — and a THIRD raw reader added without a line here fails
// the same test's membership check.
var rawEnvNames = []string{EnvUIControlJournal, EnvUIDatabase, EnvUIAppName, EnvUIAppShortName, EnvUIAppIconVariant,
	EnvUIInstanceName, EnvUILogQueryDSN}

// databaseDSNDefault is the `-db-dsn` flag's default, and the SECOND place this surface's
// configuration meets the blank policy.
//
// 🔴 IT IS `controlJournalDefault`'S RULING APPLIED TO A DIFFERENT VARIABLE, AND THE
// DUPLICATION IS ARGUED RATHER THAN ACCIDENTAL. What the two share is three lines; what
// they do not share is the REFUSAL TEXT, which is the whole operator-facing value of
// either — one names an authority that confers `admin` on nobody, the other names a
// session table that moved and an invite store that is absent. A single
// `blankPolicy(name, cost string)` helper would put those two paragraphs behind a
// parameter and make the next variable's cost a string literal at a call site. The
// predicate that must not have two spellings is `identity.ValueReducesToNothing`, and it
// does not: both call it.
//
// 🔴 THE VALUE IS RETURNED RAW, NOT TRIMMED, AND THAT IS THE ARRIVAL-PATH RULE RATHER
// THAN A COPIED LINE. `TestTheTwoArrivalPathsOfAControlJournalAgree` records the shape:
// a value that means one thing from a manifest and another from a command line is the
// defect, so this reader must not be more forgiving than the flag. Trimming here would
// make `CAIRN_UI_DB_DSN="  postgres://…  "` connect where `-db-dsn "  postgres://…  "`
// fails — `lib/pq` parses a URL DSN with `url.Parse`, which rejects a leading space —
// and would open exactly the divergence `controlJournalDefault` was written to close.
//
// ⚠ IT JUDGES THE SPELLING AND NOTHING ELSE. Whether the string is a DSN at all, whether
// the host resolves and whether the password is right are `pgstore.Open`'s to answer, and
// it answers them against the real server rather than against a pattern. A syntactic DSN
// check here would be a second, weaker validator that can disagree with the one that
// matters.
func databaseDSNDefault(get func(string) string) (string, error) {
	raw := get(EnvUIDatabase)
	if raw == "" {
		return "", nil
	}
	if identity.ValueReducesToNothing(raw) {
		return "", fmt.Errorf(
			"%s=%q reduces to nothing, so this surface would read it as UNSET: the session table would "+
				"fall back to the local file, every browser signed in against the database would be "+
				"signed out, and every invite route would tell its reader this deployment holds no "+
				"invitation store — while /healthz answered 200 and every page rendered. That is a "+
				"surface that looks healthy and cannot share anything. Refusing to start; give it a "+
				"connection string or delete the line",
			EnvUIDatabase, raw)
	}
	return raw, nil
}

// sessionFileWasConfigured answers whether the operator wrote a session-file line at all,
// as opposed to inheriting `defaultSessionFile`.
//
// 🔴 IT ASKS BOTH ARRIVAL PATHS, BECAUSE EITHER ALONE IS A NOTE THAT GOES SILENT FOR HALF
// THE DEPLOYMENTS. `flag.Visit` walks only flags actually SET on the command line — a
// value that arrived through the environment reached the flag as its DEFAULT and is
// invisible to it — so the environment is asked separately. `os.Getenv` rather than
// `envalias.OSValue` on purpose: this is "did somebody write a line", and a whitespace
// line is still a line somebody wrote.
//
// ⚠ IT DRIVES A NOTE AND NEVER A REFUSAL, WHICH IS WHY A FALSE NEGATIVE IS CHEAP HERE AND
// WOULD NOT BE ELSEWHERE. The worst it can do is stay quiet about an ignored path.
func sessionFileWasConfigured() bool {
	if os.Getenv(envSessionFile) != "" {
		return true
	}
	given := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "session-file" {
			given = true
		}
	})
	return given
}

// openDatabase connects, pings and applies the schema, under a BOUND.
//
// 🔴 THE BOUND IS THE POINT OF THE FUNCTION — see [dbConnectTimeout]. `pgstore.Open` takes
// a context and does the right thing with it; what it cannot do is choose a deadline, and
// `context.Background()` here would make this refusal one that may never arrive.
//
// ⚠ THE POOL IS NOT CLOSED ON THE ERROR PATH HERE BECAUSE `pgstore.Open` CLOSES ITS OWN:
// it returns either a `*DB` or an error, never both, and closes the pool before every
// error return it has. Adding a `Close` here would be a second owner of one resource.
func openDatabase(dsn string) (*pgstore.DB, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dbConnectTimeout)
	defer cancel()
	return pgstore.Open(ctx, dsn)
}

// providerSignIn builds the GitHub sign-in flow, or reports that this deployment has none.
//
// 🔴 THREE STATES AND THEY ARE NOT TWO. (a) No verifier variable at all: no backend, no
// flow, no button — the deployment that exists today. (b) The backend armed and NO redirect
// URL: a bearer JWT authenticates but there is no browser flow, so no button. That is a real
// configuration — a deployment that wants JWT API access and keeps the credential form for
// humans — and it is why the redirect URL and not the backend is what arms the button.
// (c) Both: the button is rendered. Returning `nil, nil` for (a) and (b) is what makes the
// row-level refusal in `internal/ui` the ONE place a missing provider is reported.
//
// 🔴 AND A REDIRECT URL SET WITHOUT A BACKEND IS A REFUSAL RATHER THAN A SILENT (a). It is
// the half-configuration shape `internal/identity`'s ledgers exist against: the operator
// wrote down a callback URL, so they expect a button, and the surface would come up healthy
// with none. The message names the variable that unblocks it.
func providerSignIn(backend *identity.SupabaseJWT, armed bool) (*identity.SupabaseOAuth, error) {
	raw := os.Getenv(EnvSupabaseRedirectURL)
	if raw != "" && identity.ValueReducesToNothing(raw) {
		return nil, fmt.Errorf(
			"%s=%q reduces to nothing, so this surface would read it as UNSET and serve a sign-in page with "+
				"no %s button while the line you wrote said otherwise. Refusing to start; give it the absolute "+
				"URL of %s on this deployment, or delete the line",
			EnvSupabaseRedirectURL, raw, ui.GitHubLabel, ui.OAuthCallbackPath)
	}
	redirect := strings.TrimSpace(raw)
	if redirect == "" {
		return nil, nil
	}
	if !armed || backend == nil {
		return nil, fmt.Errorf(
			"%s is set but no Supabase verifier is configured, so an exchanged token could never be checked "+
				"and the %s button would refuse every sign-in. Refusing to start; set $%s and $%s (the issuer "+
				"is also the URL /authorize and /token hang off), or delete $%s",
			EnvSupabaseRedirectURL, ui.GitHubLabel, identity.EnvSupabaseJWKSURL, identity.EnvSupabaseIssuer,
			EnvSupabaseRedirectURL)
	}
	// 🔴 THE CONFIGURED CALLBACK'S PATH MUST *END WITH* THE ROUTE THIS BINARY SERVES, AND
	// NOTHING CHECKED IT AT ALL. A URL pointing somewhere else — a typo, a line copied from
	// another app — built cleanly, printed a confident startup line naming the button as live,
	// and then every sign-in completed at the PROVIDER and landed on a 404 here. That is
	// precisely the failure this whole startup path is designed against: an answer decided at
	// startup and discovered at the first click.
	//
	// 🔴 IT IS A SUFFIX AND NOT AN EQUALITY, BECAUSE AN EQUALITY REFUSED A LEGITIMATE
	// DEPLOYMENT — measured, and the first draft of this check shipped it. A surface behind a
	// path-prefixing proxy is reached at `https://notes.example/cairn/sign-in/github/callback`
	// and serves `/sign-in/github/callback` after the prefix is stripped; that deployment
	// started and worked before this check existed and exited 78 with it, and the refusal's own
	// text told the operator to set a path that would then have been wrong.
	//
	// ⚠ THE ASSUMPTION THE EQUALITY RESTED ON IS WHAT WAS WRONG, AND IT WAS WRITTEN DOWN ONE
	// LINE ABOVE IT: "the scheme, host and port are the DEPLOYMENT's … the path half is this
	// repository's". A path PREFIX is the deployment's too. Only the SUFFIX is this
	// repository's, and a suffix keeps every bit of the typo-catching value: `/callback`,
	// `/auth/callback` and `/sign-in/github` are all still refused, because none of them ends
	// with the route. What it can no longer catch is a prefix that does not match the proxy's
	// — which this process cannot know either way.
	if parsed, parseErr := url.Parse(redirect); parseErr != nil {
		return nil, fmt.Errorf("%s=%q does not parse as a URL (%w). Refusing to start",
			EnvSupabaseRedirectURL, redirect, parseErr)
	} else if !strings.HasSuffix(parsed.Path, ui.OAuthCallbackPath) {
		return nil, fmt.Errorf(
			"%s=%q has path %q, which does not end with %q — the callback route this binary serves. Every "+
				"%s sign-in would complete at the provider and then land on a 404 here, with nothing in this "+
				"surface's own logs to say why, because the provider would have redirected the browser to a "+
				"path that is not a route. Refusing to start; the path must END with %s. A leading prefix is "+
				"fine and is expected behind a path-stripping proxy; the ORIGIN half is yours, and the whole "+
				"URL must match the entry in the provider's GOTRUE_URI_ALLOW_LIST",
			EnvSupabaseRedirectURL, redirect, parsed.Path, ui.OAuthCallbackPath, ui.GitHubLabel,
			ui.OAuthCallbackPath)
	}

	// 🔴 THE AUTH BASE IS THE VERIFIER'S OWN ISSUER, NOT A SECOND VARIABLE. See
	// `identity.SupabaseJWT.Issuer`: two places to name the project is a deployment that
	// verifies tokens from one and starts sign-ins at another, with nothing naming the
	// disagreement.
	return identity.NewSupabaseOAuth(identity.SupabaseOAuthConfig{
		Verifier:    backend,
		AuthBaseURL: backend.Issuer(),
		RedirectURL: redirect,
	})
}

// envDuration falls back on an unparseable value rather than refusing, which matches
// `envInt` beside it.
//
// ⚠ THAT IS THE WEAKER OF THE TWO AVAILABLE RULINGS AND IT IS THE EXISTING ONE. A
// mistyped `CAIRN_UI_SESSION_TTL` silently gets the default rather than refusing to
// start — the opposite of how `internal/identity`'s ledger treats a mistyped duration.
// It is left consistent with the neighbouring readers rather than made a one-off, and
// the divergence between this program's ad-hoc environment reads and that package's
// ledger is the thing to close, in one change, rather than here.
func envDuration(name string, fallback time.Duration) time.Duration {
	v := envalias.OSValue(name)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

func envInt(name string, fallback int) int {
	v := envalias.OSValue(name)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

// newDropAnnouncer renders the records `control.Replay` skipped that it has NOT already
// rendered — once at load, then after every successful refresh.
//
// 🔴 IT IS A SECOND COPY OF `cmd/cairn-server`'s FUNCTION OF THE SAME NAME, AND THAT IS A
// COST PAID DELIBERATELY. The shared helper would have to live in a package both programs
// import, and the only one is `internal/control`, which holds no logger by design — the
// same boundary that makes the drops DATA rather than a log line in the first place. The
// two differ in their prefix and their wording, so neither is a wrapper of the other.
//
// 🔴 ONLY WHAT IS NEW, BECAUSE A STANDING DROP RE-ANNOUNCED ON EVERY TICK IS NOISE. This
// surface refreshes on the same timer the pod does; a line per refresh for one bad journal
// line is thousands a day, and an operator who filters that stream has lost the warning
// that matters. The identity is the whole rendered claim — position, kind, credential and
// reason — so a record whose position MOVES is said again: a repeat, never a silence.
//
// ⚠ IN TOKEN-FILE MODE THIS NEVER SAYS ANYTHING, BECAUSE `tokenfile.Source` REPLAYS NO
// JOURNAL AND CARRIES NO DROPS. It is called unconditionally anyway rather than guarded on
// `journal != ""`, so there is one code path and no second place to get the condition
// wrong.
func newDropAnnouncer(journal string, model func() control.Model, warn func(string)) func() {
	announced := map[string]struct{}{}
	return func() {
		for _, d := range model().Dropped {
			line := fmt.Sprintf(
				"cairn-ui: WARNING the control journal %s: %s. The rest of the file loaded and this "+
					"surface is serving an authority WITHOUT that credential. Delete or correct that "+
					"line; nothing here rewrites an append-only journal",
				journal, d)
			if _, said := announced[line]; said {
				continue
			}
			announced[line] = struct{}{}
			warn(line)
		}
	}
}

// openAuthority builds the ONE control-plane authority this surface reads.
//
// 🔴 IT RETURNS EXACTLY ONE CACHE AND THE TWO BRANCHES ARE EXCLUSIVE. A journal makes
// the authority WRITABLE — `control.FileStore` implements `control.Writer`, so
// `Cache.ApplyNow` records a grant; the token file does not, so the same call refuses
// with `control.ErrAuthorityReadOnly`. Everything downstream is identical either way,
// which is what keeps the share flow one code path rather than two.
//
// ⚠ THE TOKEN FILE IS STILL LOADED AND STILL REQUIRED TO BE NON-EMPTY IN THE
// PROJECTION BRANCH, AND NOT LOADED AT ALL IN THE JOURNAL BRANCH. A journal carries its
// own credentials (`EventCredentialIssued`), so reading the token file there would be
// the second authority this function exists to avoid.
func openAuthority(journal, storeRoot, tokenFile string) (*control.Cache, error) {
	if journal != "" {
		// 🔴 THE PATH IS REQUIRED TO EXIST AND TO BE A FILE, BECAUSE `OpenFileStore`
		// CREATES IT AND AN EMPTY JOURNAL REPLAYS CLEAN. `control.OpenFileStore` does
		// `MkdirAll` then `O_CREATE`, so a TYPO or an unmounted volume is not an error to
		// it: the file is created, `Refresh` replays zero events successfully, and this
		// program starts — announcing `sharing writable` — with an authority holding no
		// users, no scopes and no credentials. Every sign-in then answers 401 and every
		// page is empty. That is the shape every startup refusal in this file exists
		// against: a surface that passes its health check and can serve nobody. Measured
		// on the built binary with a deliberately misspelled path — `/healthz` 200,
		// `GET /sign-in` 200, `POST /sign-in` 401 for any credential, and the misspelled
		// file created at 0 bytes.
		//
		// ⚠ THE CHECK IS `Stat` BEFORE THE OPEN, so this program never creates the file it
		// is complaining about. An operator bootstrapping a genuinely new deployment seeds
		// the journal with `cairn-server -create-user`; this binary is a READER of the
		// control plane and has no business minting one.
		//
		// 🔴 AND IT IS ONLY HALF THE GUARD — THE OTHER HALF IS
		// `refuseAnAuthorityNobodyCanSignInTo`, AFTER THE REFRESH, BECAUSE THE HAZARD IS A
		// STATE AND NOT A FILE SIZE. A first draft refused `info.Size() == 0` and called it
		// done. Measured: a journal holding a single NEWLINE replays clean, and the surface
		// came up announcing `sharing writable`, answered `/healthz` 200 and could
		// authenticate nobody — the exact shape the refusal names, one byte outside its
		// reach. That is this repository's "a guard can be SPELLED rather than STRUCTURAL"
		// rule, and the spelling here was a byte count. See that function for the SECOND
		// spelling that was also walked around, and for what the guard asks now.
		if info, statErr := os.Stat(journal); statErr != nil {
			return nil, fmt.Errorf("the control journal %s cannot be read (%w), so the authority would hold "+
				"no users, no scopes and no credentials — this program would start, answer its health "+
				"check and refuse every sign-in. Refusing to start; check the path and the mount, and "+
				"seed a new control plane with `cairn-server -create-user` rather than here",
				journal, statErr)
		} else if info.IsDir() {
			return nil, fmt.Errorf("the control journal %s is a DIRECTORY, not a journal file", journal)
		}
		src, err := control.OpenFileStore(journal)
		if err != nil {
			return nil, fmt.Errorf("the control journal %s cannot be opened (%w), so the authority has "+
				"nothing to answer from. Refusing to start; mount a writable volume for it and restart",
				journal, err)
		}
		return control.NewCache(src, control.CacheOptions{MaxAge: authorityMaxAge}), nil
	}

	tokens, err := authz.LoadTokens(tokenFile, envalias.Environ(), func(line string) {
		fmt.Fprintln(os.Stderr, "cairn-ui: "+line)
	})
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 {
		return nil, errors.New("the token table is empty: the UI is not served without a credential")
	}

	// 🔴 THE AUTHORITY IS THE SAME PROJECTION THE POD USES, BUILT THE SAME WAY. A
	// second way to read the token file would be a second answer to "who may see
	// what", and the first thing two answers lose is agreement.
	//
	// ⚠ `Records` RETURNS A FIXED TABLE HERE, WHERE THE POD'S IS SWAPPABLE UNDER
	// SIGHUP. This binary has no reload path yet, so a revoked credential takes a
	// restart to stop working — stated because it is a real operational difference
	// from the pod and not a property anybody should assume from the shared type.
	return control.NewCache(tokenfile.Source{
		StoreRoot: storeRoot,
		Records:   func() []authz.TokenRecord { return tokens },
	}, control.CacheOptions{MaxAge: authorityMaxAge}), nil
}

// refuseAnAuthorityNobodyCanSignInTo is the STATE half of the control-journal guard.
//
// 🔴 IT TESTS THE SIGN-IN PRECONDITION ITSELF — A LIVE CREDENTIAL WHOSE PRINCIPAL THE
// MODEL HOLDS — AND THAT IS THE THIRD SPELLING OF THIS GUARD, THE FIRST TWO HAVING BEEN
// PROXIES THAT THE HAZARD WALKED AROUND. Draft 1 refused `info.Size() == 0`; a journal
// holding a single NEWLINE replays clean, so the surface came up announcing
// `sharing writable` and served nobody, one byte outside the check. Draft 2 refused
// `len(Model().Users) == 0` — and `cairn-server -create-user`, which this guard's own
// error text prescribes as the remedy, writes a user and **no credential**
// (`createuser.go`: "Never a token: this path mints no credential at all"). So following
// the remedy produced exactly the state the refusal promises to prevent, and the guard
// passed it. Measured end to end on both built binaries.
//
// `control.Authenticate` matches a presented token against LIVE credentials and then
// requires `PrincipalFor` to know the principal, so "can anybody sign in at all" is
// precisely the count below. A proxy for it can always be walked around; this is the
// question itself.
//
// ✅ AND THE CONSEQUENCE THAT USED TO BE A GAP IS CLOSED — THE PARAGRAPH IS KEPT RATHER
// THAN DELETED BECAUSE A COMMENT IS A CLAIM TOO, AND THIS ONE WAS THE REASON THE REFUSAL'S
// TEXT SAID WHAT IT SAID. It read: "**no tool in this repository writes
// `EventCredentialIssued` into a journal.** `-create-user` does not, and there is no
// `-issue-credential`. So a journal-backed `cairn-ui` cannot be brought up sign-in-capable
// BY ANY TOOL HERE." All three sentences are now false. `cairn-server -issue-credential`
// mints a token, writes only its digest, and emits the token once; a journal it has been
// run against passes this guard, which is pinned by
// `TestAJournalAnIssuedCredentialMakesSignInCapableIsAdmitted` below.
//
// ⚠ WHAT DOES NOT CHANGE IS THE GUARD, AND THAT IS THE POINT RATHER THAN AN OVERSIGHT.
// `-create-user` still mints a user and NO credential, so the state this refuses is still
// reachable by following the obvious first command — the remedy moved, the hazard did not.
//
// ⚠ "NO TOOL HERE CAN" WAS NEVER "IT CANNOT", AND AN EARLIER DRAFT SAID THE WIDER THING —
// that the mode was "not a sign-in-capable deployment today". MEASURED FALSE even then:
// appending one `{"kind":"credential-issued",…}` line to a `-create-user` journal made this
// binary start and a real browser sign-in succeed (303, then 200 on `/`). The gap was
// TOOLING and it is the tooling that landed; the record is kept because an operator who
// believed the wider sentence would have abandoned a mode that worked.
//
// ⚠ IT IS SCOPED TO THE JOURNAL BRANCH, DELIBERATELY. The token-file projection
// synthesizes a credential per row, so this could never fire there — and `openAuthority`
// already refuses an empty token table, which is that branch's equivalent.
//
// ⚠ AND IT EQUATES "NOBODY CAN SIGN IN" WITH "SERVES NOBODY", WHICH IS ONE PATH SHORT.
// `identity.CookieSession` resolves a live browser session from the session table and
// `PrincipalFor`, consulting NO credential — so a deployment mid-rotation (every credential
// revoked, the replacement not yet issued) is still serving every signed-in browser, and
// this guard turns the next restart into a refusal that ends those sessions.
//
// 🔴 THE REASON THAT TRADE WAS ACCEPTED IS RETRACTED, AND THE TRADE IS LEFT STANDING. It read
// "That is the right trade for a surface nothing deploys — coming up unable to authenticate
// anybody is the louder failure". The premise died in the commit that wrote this retraction:
// the surface IS deployed and public, so a refusal to start now ends live sessions on a live
// surface rather than failing loudly on a hand-run binary. The trade is still judged right —
// a surface that comes up able to authenticate NOBODY is worse than one that refuses, and the
// state is reachable by following the obvious first command — but it is now a decision about
// production and not about a convenience. ⚠ Note the shape: this is the same premise the JWKS
// fetch used to reason its way to a startup exit, and that one WAS wrong; they are different
// because a missing credential means nobody can get in at all, while a missing key set leaves
// the credential form working. It is named here rather than discovered during a rotation.
func refuseAnAuthorityNobodyCanSignInTo(authority *control.Cache, journal string) error {
	if journal == "" {
		return nil
	}
	m := authority.Model()
	usable := 0
	for _, c := range m.Credentials {
		if !c.Live() {
			continue
		}
		if _, known := m.PrincipalFor(c.PrincipalKind, c.PrincipalID); known {
			usable++
		}
	}
	if usable > 0 {
		return nil
	}
	// 🔴 THE REMEDY IS NAMED AS A COMMAND, BECAUSE THIS TEXT IS THE WHOLE OF WHAT AN
	// OPERATOR GETS. The previous version said no tool here could fix it and offered a
	// hand-appended journal line; that was true when written and is false now, and a
	// refusal that sends somebody to hand-edit an append-only authority — with a live
	// secret in their clipboard — when a command exists is the worst of the two.
	// 🔴 THE COUNT SAYS WHAT IT COUNTS, BECAUSE THE BARE ONE UNDERCOUNTED IN EXACTLY THE
	// CASE THIS REFUSAL FIRES FOR. `len(m.Credentials)` is records LOADED; a journal whose
	// three credential lines were all dropped at replay reported "0 credential record(s)",
	// which reads as a journal nobody ever issued into and sends the operator to mint
	// another rather than to the line above naming the three that were skipped.
	return fmt.Errorf("the control journal %s materialized an authority with NO USABLE CREDENTIAL "+
		"(%d user(s), %d credential record(s) LOADED, 0 of them live and attributable, and %d "+
		"record(s) DROPPED at replay and named on the WARNING line(s) above), so "+
		"`control.Authenticate` can match nothing and every sign-in would answer 401 — this program "+
		"would come up, announce itself writable and serve nobody. Refusing to start. ⚠ NOTE THAT "+
		"`cairn-server -create-user` DOES NOT FIX THIS: it mints a user and no credential. What "+
		"does fix it is `cairn-server -issue-credential -principal <usr_… or prj_…>` against THIS "+
		"journal, which mints a token, writes only its SHA-256 digest, and emits the token once — "+
		"to stdout, or with -token-out <path> to a file it creates at mode 0600. ⚠ If you instead "+
		"hand-append a `credential-issued` record, note that `token_hash` is the SHA-256 HEX DIGEST "+
		"of the token and NEVER the token — a raw secret pasted there is written to the file like "+
		"any other line (nothing validates a journal you edit by hand) and then DROPPED at every "+
		"replay as 'not a 64-character hex digest', so the credential simply does not exist while "+
		"the secret sits in an append-only file that cannot be rewritten. Either case of hex is "+
		"accepted and the model lowercases it, so a digest as `Get-FileHash` or `certutil "+
		"-hashfile` spells it works as written",
		journal, len(m.Users), len(m.Credentials), len(m.Dropped))
}

// bindIsReachable answers whether this listen address admits anybody but the local host.
//
// 🔴 IT FAILS TOWARDS REACHABLE, WHICH IS THE SAFE DIRECTION. An address this cannot parse
// — a hostname, an empty string, something malformed — is treated as reachable, so the
// trusted-proxy refusal applies. The alternative fails towards "loopback", which would let
// a typo'd bind silently serve the internet with a one-bucket limiter.
//
// ⚠ `0.0.0.0` AND `::` ARE REACHABLE, and they are the DEFAULT for `-host`. That is
// deliberate: an unconfigured run of this binary is a run that refuses until somebody has
// thought about the allowlist, which is the same posture `cmd/cairn-server` takes on its
// token file.
func bindIsReachable(host string) bool {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return true
	}
	return !addr.IsLoopback()
}

// refuseASourceJournalThatIsAnotherFile is the sources journal resolving to a file this program
// already writes. Both sides are resolved by `codesrc.ResolveJournalPath` — the resolution the
// sources path itself went through — so a symlinked spelling of the same file is caught; a path
// that does not resolve (unset, or refused for its own reason elsewhere) is not compared.
func refuseASourceJournalThatIsAnotherFile(storeRoot, sources string, others map[string]string) error {
	for flagName, other := range others {
		if other == "" {
			continue
		}
		resolved, err := codesrc.ResolveJournalPath(storeRoot, other)
		if err != nil {
			continue
		}
		if resolved == sources {
			return fmt.Errorf("$%s resolves to %s, which is this program's %s: a sources record appended "+
				"there would corrupt it. Give the sources journal its own file", codesrc.EnvJournal, sources, flagName)
		}
	}
	return nil
}
