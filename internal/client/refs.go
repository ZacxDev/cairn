package client

import (
	"errors"
	"fmt"
	"sort"

	"github.com/ZacxDev/cairn/internal/report"
	"github.com/ZacxDev/cairn/internal/store"
)

// Refs is `refs (--scope S | --all-scopes) [--no-sync] [--json]`: every ref the cached entries
// make addressable, and every one of them that is AMBIGUOUS — a ref that resolves to more than one
// entry surfaces nothing on `recall --ref`, so a collision is content nobody can reach.
//
// 🔴 THE RESOLVER IS THE ONLY JUDGE. Each candidate an entry makes addressable — its bare slug,
// its kind-qualified ref and each normalized alias — is fed back through `store.ResolveRefTiered`,
// the function `recall --ref` and the pod resolve with, and a collision is exactly an
// `AmbiguousRefError` coming out (with its tier and candidates). An alias that merely equals
// ANOTHER entry's slug is not reported: the filename tier wins there, so the resolver has no
// ambiguity to report.
//
// `--all-scopes` walks every configured instance and counts each scope ONCE, in the instance the
// routing table sends it to (`routes`). A scope cached on an instance the table routes it AWAY
// from is listed under that instance's `not_routed_here`, never counted, because its copy is not
// the one any read or write uses. `refs_tried` is the denominator, so "0 collisions" can be told
// apart from "nothing was walked".
//
// 🔴 AN UNROUTED SCOPE IS LOUD, NOT A QUIET LIST ENTRY. A cached scope `routing.AliasFor` REFUSES
// (the table names it nowhere on a multi-instance host, or names an instance this host lacks) is
// what `recall --scope` refuses at 11. Listing it beside the routed-elsewhere copies at exit 0
// let a consumer that reads only `scopes` drop its entries without a sign. It goes in the
// instance's `unrouted`, is named on stderr, and the run exits 11 — the document is still printed.
//
// 🔴 AN UNREAD INSTANCE IS `search --all-scopes`'s PARTIAL: what the instances that answered hold
// is still printed (with `--json`, the document), the unread ones are named in `unread_instances`
// and in a `PARTIAL` line on stderr, and the run exits non-zero with the unread state's code (3).
//
// Exit codes are the reader's: 0 answered (a `--scope` the cache does not hold included — status
// `scope-absent`, `recall`'s and `associate`'s answer), 2 usage, 3/4 a cache that could not be
// read or dated (with `--all-scopes`, a PARTIAL answer), 5 a walked scope holds a malformed entry
// (it is listed and the rest still answered), 11 an unrouted scope (`--scope`: nothing printed;
// `--all-scopes`: the document is printed and names it). With `--all-scopes` the exit is the
// HIGHEST that applies; the document's `unread_instances`, `unrouted` and `malformed` say which.
func Refs(env Env, opts Options) (int, error) {
	if opts.AllScopes && opts.Scope != "" {
		fmt.Fprintln(env.Stderr, "cairn: refs takes --scope/--repo OR --all-scopes, not both")
		return ExitUsage, nil
	}
	routing, err := Discover(nil)
	if err != nil {
		return 0, err
	}
	doc := refsDoc{Schema: JSONSchema, Verb: "refs", Status: RefsStatusAnswered,
		Instances: []refsInstance{}, UnreadInstances: []string{}}
	worst := ExitOK
	absentScope := ""
	if !opts.AllScopes {
		scope, reason := ScopeOrReason(opts.Scope, opts.Repo)
		if reason != "" {
			fmt.Fprintln(env.Stderr, reason)
			return ExitUsage, nil
		}
		alias, label, cache, err := readInstance(opts, scope)
		if err != nil {
			return 0, err
		}
		folded := store.NormalizeRef(scope)
		inst, code, err := refsOverInstance(env, opts, alias, label, cache, func(index *store.Index) refsPick {
			if !index.HasScope(scope) {
				env.recordRead(alias, folded)
				return refsPick{}
			}
			return refsPick{here: []string{folded}}
		})
		if err != nil {
			return 0, err
		}
		if inst == nil {
			return code, nil
		}
		// 🔴 A SCOPE THE CACHE DOES NOT HOLD IS AN ANSWER, NOT A USAGE ERROR — `recall`'s and
		// `associate`'s: status `scope-absent`, exit 0, the same for "never existed" and "not
		// visible to this credential".
		if len(inst.Scopes) == 0 {
			doc.Status = RefsStatusScopeAbsent
			absentScope = scope
		}
		doc.Instances = append(doc.Instances, *inst)
		worst = max(worst, code)
	} else {
		if refusal := refuseSharedCache(env, routing, opts, "refs --all-scopes"); refusal != 0 {
			return refusal, nil
		}
		for _, instance := range routing.Instances {
			cache, err := instanceCache(opts, instance.Alias)
			if err != nil {
				return 0, err
			}
			label := instanceLabel(routing, instance.Alias)
			inst, code, err := refsOverInstance(env, opts, instance.Alias, label, cache, func(index *store.Index) refsPick {
				var pick refsPick
				for _, scope := range index.Scopes() {
					routed, rerr := routing.AliasFor(scope)
					switch {
					case rerr != nil:
						pick.unrouted = append(pick.unrouted, scope)
						fmt.Fprintf(env.Stderr, "🔴 cairn: refs --all-scopes: scope %s is cached on instance `%s` "+
							"but has no route, so its entries are NOT counted (recall --scope refuses it at %d): %v\n",
							store.PyRepr(scope), instance.Alias, ExitUnrouted, rerr)
					case routed == instance.Alias:
						pick.here = append(pick.here, scope)
					default:
						pick.elsewhere = append(pick.elsewhere, scope)
					}
				}
				return pick
			})
			if err != nil {
				return 0, err
			}
			if inst == nil {
				doc.UnreadInstances = append(doc.UnreadInstances, instance.Alias)
				worst = max(worst, code)
				continue
			}
			doc.Instances = append(doc.Instances, *inst)
			worst = max(worst, code)
			if len(inst.Unrouted) > 0 {
				worst = max(worst, ExitUnrouted)
			}
		}
		if len(doc.UnreadInstances) > 0 {
			fmt.Fprintf(env.Stderr, "🔴 cairn: PARTIAL — %d of %d instance(s) could not be read "+
				"(%s). What is printed is what the instances that ANSWERED hold; it is NOT an answer "+
				"about the ones that did not, and '0 collisions' does not cover them.\n",
				len(doc.UnreadInstances), len(routing.Instances), joinComma(doc.UnreadInstances))
		}
	}
	if opts.JSON {
		if err := writeJSON(env.Stdout, doc); err != nil {
			return 0, err
		}
		return worst, nil
	}
	if absentScope != "" {
		fmt.Fprintf(env.Stdout, "%s\t%s\n", RefsStatusScopeAbsent, absentScope)
		return worst, nil
	}
	for _, inst := range doc.Instances {
		for _, sc := range inst.Scopes {
			for _, c := range sc.Collisions {
				fmt.Fprintf(env.Stdout, "collision\t%s\t%s\t%s\t%s\n", sc.Scope, c.Ref, c.Tier, joinComma(c.Candidates))
			}
			fmt.Fprintf(env.Stderr, "cairn: %s: %d ref(s) tried, %d collision(s)\n", sc.Scope, sc.RefsTried, len(sc.Collisions))
		}
	}
	return worst, nil
}

// The `refs` document's statuses. `scope-absent` is `recall`'s own spelling.
const (
	RefsStatusAnswered    = "answered"
	RefsStatusScopeAbsent = report.StatusScopeAbsent
)

// refsPick is which cached scopes one instance's walk counts (`here`), lists as routed to
// another instance (`elsewhere`), and lists as having no route at all (`unrouted`).
type refsPick struct {
	here, elsewhere, unrouted []string
}

// refsOverInstance loads one instance's cache and walks the scopes `pick` chooses. A nil
// instance with a code means the cache could not be read (banner already printed).
func refsOverInstance(env Env, opts Options, alias, label, cache string,
	pick func(*store.Index) refsPick) (*refsInstance, int, error) {
	state, err := ResolveState(cache, opts.NoSync, "", opts.Timeout, alias)
	if err != nil {
		return nil, 0, err
	}
	if state.ExitHint != 0 {
		fmt.Fprintln(env.Stderr, BannerNamed(state.Name, state.Detail, label))
		return nil, state.ExitHint, nil
	}
	index, err := store.LoadStore(cache, "walked", store.Unrestricted())
	if err != nil {
		return nil, 0, err
	}
	chosen := pick(index)
	inst := &refsInstance{Instance: alias, CacheRoot: cache, State: state.Name,
		StateDetail: state.Detail, Scopes: []refsScope{}, NotRoutedHere: nonNil(chosen.elsewhere),
		Unrouted: nonNil(chosen.unrouted)}
	code := ExitOK
	for _, scope := range chosen.here {
		env.recordRead(alias, scope)
		sc, err := refsForScope(index, scope)
		if err != nil {
			return nil, 0, err
		}
		if len(sc.Malformed) > 0 {
			code = ExitCorrupt
		}
		inst.Scopes = append(inst.Scopes, sc)
	}
	return inst, code, nil
}

func refsForScope(index *store.Index, scope string) (refsScope, error) {
	entries, err := index.Entries(scope)
	if err != nil {
		return refsScope{}, err
	}
	sc := refsScope{Scope: scope, Entries: []refsEntry{}, Collisions: []refsCollision{},
		Malformed: malformedJSON(index.MalformedIn(scope))}
	candidates := map[string]bool{}
	for _, e := range entries {
		sc.Entries = append(sc.Entries, refsEntry{Ref: e.Ref(), Filename: e.Filename, Slug: e.Slug,
			Kind: e.Kind, Aliases: nonNil(e.Aliases)})
		candidates[e.Slug] = true
		candidates[e.Ref()] = true
		for _, a := range e.Aliases {
			candidates[a] = true
		}
	}
	refs := make([]string, 0, len(candidates))
	for r := range candidates {
		refs = append(refs, r)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		_, _, rerr := store.ResolveRefTiered(ref, index, scope)
		var amb *store.AmbiguousRefError
		switch {
		case rerr == nil:
		case errors.As(rerr, &amb):
			sc.Collisions = append(sc.Collisions, refsCollision{Ref: ref, Tier: amb.Tier,
				Candidates: nonNil(amb.Candidates)})
		default:
			return refsScope{}, rerr
		}
	}
	sc.RefsTried = len(refs)
	return sc, nil
}

type refsDoc struct {
	Schema          int            `json:"schema"`
	Verb            string         `json:"verb"`
	Status          string         `json:"status"`
	Instances       []refsInstance `json:"instances"`
	UnreadInstances []string       `json:"unread_instances"`
}

type refsInstance struct {
	Instance      string      `json:"instance"`
	CacheRoot     string      `json:"cache_root"`
	State         string      `json:"state"`
	StateDetail   string      `json:"state_detail"`
	Scopes        []refsScope `json:"scopes"`
	NotRoutedHere []string    `json:"not_routed_here"`
	Unrouted      []string    `json:"unrouted"`
}

type refsScope struct {
	Scope      string          `json:"scope"`
	RefsTried  int             `json:"refs_tried"`
	Entries    []refsEntry     `json:"entries"`
	Collisions []refsCollision `json:"collisions"`
	Malformed  []jsonMalformed `json:"malformed"`
}

type refsEntry struct {
	Ref      string   `json:"ref"`
	Filename string   `json:"filename"`
	Slug     string   `json:"slug"`
	Kind     string   `json:"kind"`
	Aliases  []string `json:"aliases"`
}

type refsCollision struct {
	Ref        string   `json:"ref"`
	Tier       string   `json:"tier"`
	Candidates []string `json:"candidates"`
}
