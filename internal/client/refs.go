package client

import (
	"errors"
	"fmt"
	"sort"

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
// routing table sends it to (`routes`); a scope cached on an instance it is not routed to is
// listed under that instance's `not_routed_here`, never counted, because its copy is not the one
// any read or write uses. `refs_tried` is the denominator, so "0 collisions" can be told apart
// from "nothing was walked".
//
// Exit codes are the reader's: 0 answered, 2 usage (and an unknown `--scope`), 3/4 a cache that
// could not be read or dated, 5 when a walked scope holds a malformed entry (it is listed and the
// rest still answered), 11 an unrouted `--scope`.
func Refs(env Env, opts Options) (int, error) {
	if opts.AllScopes && opts.Scope != "" {
		fmt.Fprintln(env.Stderr, "cairn: refs takes --scope/--repo OR --all-scopes, not both")
		return ExitUsage, nil
	}
	routing, err := Discover(nil)
	if err != nil {
		return 0, err
	}
	doc := refsDoc{Schema: JSONSchema, Verb: "refs", Instances: []refsInstance{}}
	worst := ExitOK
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
		inst, code, err := refsOverInstance(env, opts, alias, label, cache, func(index *store.Index) ([]string, []string, bool) {
			if !index.HasScope(scope) {
				return nil, nil, false
			}
			return []string{store.NormalizeRef(scope)}, nil, true
		})
		if err != nil {
			return 0, err
		}
		if inst == nil {
			return code, nil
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
			inst, code, err := refsOverInstance(env, opts, instance.Alias, label, cache, func(index *store.Index) ([]string, []string, bool) {
				var here, elsewhere []string
				for _, scope := range index.Scopes() {
					routed, rerr := routing.AliasFor(scope)
					if rerr == nil && routed == instance.Alias {
						here = append(here, scope)
					} else {
						elsewhere = append(elsewhere, scope)
					}
				}
				return here, elsewhere, true
			})
			if err != nil {
				return 0, err
			}
			if inst == nil {
				return code, nil
			}
			doc.Instances = append(doc.Instances, *inst)
			worst = max(worst, code)
		}
	}
	if opts.JSON {
		if err := writeJSON(env.Stdout, doc); err != nil {
			return 0, err
		}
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

// refsOverInstance loads one instance's cache and walks the scopes `pick` chooses. A nil
// instance with a code means the walk refused (banner already printed).
func refsOverInstance(env Env, opts Options, alias, label, cache string,
	pick func(*store.Index) (here, elsewhere []string, ok bool)) (*refsInstance, int, error) {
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
	scopes, elsewhere, ok := pick(index)
	if !ok {
		fmt.Fprintf(env.Stderr, "cairn: refs: the cache holds no scope %s\n", store.PyRepr(opts.Scope))
		return nil, ExitUsage, nil
	}
	inst := &refsInstance{Instance: alias, CacheRoot: cache, State: state.Name,
		StateDetail: state.Detail, Scopes: []refsScope{}, NotRoutedHere: nonNil(elsewhere)}
	code := ExitOK
	for _, scope := range scopes {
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
	Schema    int            `json:"schema"`
	Verb      string         `json:"verb"`
	Instances []refsInstance `json:"instances"`
}

type refsInstance struct {
	Instance      string      `json:"instance"`
	CacheRoot     string      `json:"cache_root"`
	State         string      `json:"state"`
	StateDetail   string      `json:"state_detail"`
	Scopes        []refsScope `json:"scopes"`
	NotRoutedHere []string    `json:"not_routed_here"`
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
