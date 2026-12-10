{
  description = "cairn — a hosted store for per-subsystem engineering notes: a scoped, token-authorised API pod and the client that syncs and reads it";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
  };

  outputs = { self, nixpkgs }:
    let
      # Darwin is listed because the CLIENT is a static Go binary and has no
      # reason not to build there. The IMAGE is Linux-only, and is exposed only on
      # Linux rather than failing at evaluation with a `dockerTools` error.
      # 🔴 `x86_64-darwin` IS DELIBERATELY ABSENT, AND ITS ABSENCE IS LOAD-BEARING.
      # nixpkgs 26.11 — which `flake.lock` pins — DROPPED that platform, so
      # listing it made `nix flake show` and `nix flake check --all-systems`
      # exit 1 for the whole flake, not just for that attribute. The canonical
      # "is this flake healthy" commands were therefore red from the first
      # commit, and the CI `nix` job could not see it because that job builds
      # three explicit `x86_64-linux` attributes and never evaluates the rest.
      # Re-add it only against a nixpkgs that still has it.
      systems = [ "x86_64-linux" "aarch64-linux" "aarch64-darwin" ];
      linuxSystems = [ "x86_64-linux" "aarch64-linux" ];

      forSystems = list: f: nixpkgs.lib.genAttrs list (system: f nixpkgs.legacyPackages.${system});
      forAll = forSystems systems;

      # 🔴 THE VERSION IS DERIVED, NEVER A LITERAL. A hand-maintained version
      # string is a claim nobody re-checks: it keeps its old value across the
      # commit that should have moved it, so an artefact ships mislabelled while
      # looking right, and every later reading of "which code is this" is wrong.
      # A git revision cannot disagree with the tree it was built from.
      # `dirtyShortRev` appears when the build came from a modified working
      # tree, which is itself the fact a reader of the tag most wants.
      version = self.shortRev or self.dirtyShortRev or "unknown";

      # 🔴 THE POD'S RUNTIME CONTRACT, IN ONE PLACE. `serverEnv`, `serverUid` and `serverPort`
      # are the single nix-side statement of it; `mkGoServerImage` DERIVES its env, uid, port
      # and exposed port from them, and `tests/test_flake_go_image_runtime_contract.py` pins
      # that it stays derived rather than copied.
      #
      # 🔴 `serverEnv` IS EMPTY, AND THAT IS A FACT ABOUT TODAY, NOT ABOUT THE MECHANISM. The
      # image's `Env` is `serverEnv // { PATH; SSL_CERT_FILE; }`, so a variable added here
      # reaches the pod and cannot be forgotten on it. It held `HOME` and two CPython knobs
      # for the retired Python pod (whose reader evaluated `Path.home()` at import time), all
      # subtracted from the Go pod by name; with that pod deleted the subtraction had nothing
      # left to subtract from, so the binding was emptied rather than the mechanism removed.
      # Nothing in `go list -deps ./cmd/cairn-server` reads `$HOME` (every such call is under
      # `internal/client`, which the server does not import) — re-run that before adding one.
      #
      # 🔴 THE IMAGE SETS NO STORE VARIABLE IN EITHER SPELLING, AND THAT IS A DECISION RATHER
      # THAN AN OMISSION. `SUBSYSTEM_STORE_ROOT=/data`, `SUBSYSTEM_STORE_PORT=8102` and
      # `SUBSYSTEM_STORE_TOKEN_FILE=/run/secrets/subsystem-store/token` were here, and are gone.
      # Two measurements decided it:
      #
      #   * THEY CONFIGURED NOTHING. Each value was byte-identical to the code default the
      #     server falls back to with the variable unset — `cmd/cairn-server/main.go`'s
      #     `defaultStore`/`defaultPort`/`defaultTokenFile` (and, while it existed, the Python
      #     server's). Measured with `env -i`: the server names
      #     `/run/secrets/subsystem-store/token` in its token-file refusal. So removing them
      #     moved no resolved value; `tests/test_server_deployment_defaults.py` pins those
      #     defaults against what a Deployment assumes now that the image does not state them.
      #   * THEY COST THREE DEPRECATION WARNINGS AT EVERY POD START. The resolver sweeps the
      #     WHOLE process environment, and the image's own `ENV` is part of it — so the pod
      #     emitted three unactionable lines nobody could clear from a manifest.
      #
      # 🔴 AND IT CLOSES THE SHADOWING HAZARD AT THE ROOT. An image `ENV` is a DEFAULT present
      # whether or not the manifest mentions it, and new-name-wins would let a
      # `CAIRN_STORE_ROOT` baked here outrank a Deployment that explicitly set
      # `SUBSYSTEM_STORE_ROOT`. With no image default there is nothing to outrank a manifest,
      # in either spelling.
      #
      # ⚠ THE ACCEPTED COST, STATED SO IT IS NOT REDISCOVERED AS A BUG. `docker inspect` and
      # this file no longer show where the store lives, which port it binds or where the
      # token is read from. The operator took that trade knowingly; `STORE_DEFAULTS` in
      # `tests/test_server_deployment_defaults.py` is the one declared constant holding all
      # three values. The startup line prints `listening on <host>:<port> store=<root>
      # token-ids=…` — two of the three; the token PATH appears as `-h`'s flag default and in
      # the `token file <path> absent` notice only.
      serverEnv = { };
      serverUid = 65532;
      serverPort = 8102;

      # 🔴 THE UI'S PORT AND SESSION DIRECTORY ARE THEIR OWN BINDINGS, AND THEY ARE
      # PINNED AGAINST THE GO SOURCE RATHER THAN DERIVED FROM THE POD'S.
      #
      # They cannot come from `serverPort`: the UI binds a DIFFERENT port (the pod is
      # 8102, this is 8103), and collapsing them is the collision the separate number
      # exists to avoid. So this IS a second statement of a value — the exact hazard
      # `mkGoServerImage`'s header warns about — and the answer is not to pretend it is
      # derived but to make the duplication MEASURED:
      # `tests/test_flake_ui_image_runtime_contract.py` reads `defaultPort` and
      # `defaultSessionFile` out of `cmd/cairn-ui/main.go` and fails when either side
      # moves alone. There is no Dockerfile for this surface, so the Go source is the
      # only other statement of these values and is therefore what to pin against.
      #
      # ⚠ `uiSessionDir` IS THE *DIRECTORY* WHILE THE SOURCE DECLARES A *FILE*
      # (`/var/lib/cairn-ui/sessions`). An image can create and own a directory, not a
      # file the process has yet to write, and the deployment mounts a volume there — so
      # the binding is the dirname and the test derives it from the source constant
      # rather than carrying the path twice. 🔴 IT IS DELIBERATELY NOT UNDER `/data`:
      # `cmd/cairn-ui/main.go` gives the long reason, and the short one is that `/data`'s
      # documented operations are "enumerate" and "overwrite wholesale", which is not
      # where a table of live session credentials goes.
      uiPort = 8103;
      uiSessionDir = "/var/lib/cairn-ui";

      # 🔴 THE INTERPRETER IS PINNED TO THE ONE THE SUITE ACTUALLY RUNS UNDER.
      # `pkgs.python3` follows nixpkgs and was 3.14 here, while CI pins
      # `python-version: "3.12"` — so a check built on it ran an interpreter
      # NOTHING in this repo had ever run the suite against, and a lock bump could
      # move it again silently. Nothing SHIPPED uses it any more (the Python
      # client and pod are retired); the devShell and the Python-driven checks do.
      # Change this in the same commit as the CI matrix, never alone.
      python = pkgs: pkgs.python312;

      # 🔴 THE POD IS OPERATED THROUGH `kubectl exec`, SO THE IMAGE MUST CARRY A
      # SHELL AND A TAR. This is not convenience: with `contents` set to the
      # code alone, the image has NO `PATH` and no `sh`/`tar`/`find`/`cut`, and
      # every documented operational procedure breaks on an image that
      # otherwise starts, passes health checks and serves —
      #   * `server/seed.sh` pushes the store with `kubectl exec … -- tar -xf -`
      #     and runs its containment guard through `sh -c` — so a pod built this
      #     way CANNOT BE SEEDED, and `server/README.md` says seeding by hand is
      #     the only path there is;
      #   * `server/README.md`'s token-revocation procedure is
      #     `kubectl exec … -- sh -c 'kill -HUP 1'` — so a LEAKED CREDENTIAL
      #     could not be revoked without deleting the pod.
      # busybox rather than coreutils+gnutar+findutils: it supplies every one of
      # those applets in ~2 MB, and the procedures use only POSIX spellings.
      #
      # 🔴 `serverPath` MUST NAME A DIRECTORY THE APPLETS ACTUALLY LAND IN, and
      # `serverTools` MUST REACH `contents`. Both are asserted for the pod by
      # `tests/test_flake_go_image_runtime_contract.py`, and BOTH assertions
      # exist because their absence was measured (on the retired Python image): with the guard pinning only
      # the two bindings, a mutant that reverted `contents` to `[ tree ]` and a
      # mutant that set `serverPath = "/nonexistent"` EACH SURVIVED the whole
      # suite while restoring the exact defect the guard was written for — a
      # pod that starts, serves, and cannot be seeded or rotated.
      #
      # ⚠ An earlier version of this comment said `serverPath` was "asserted
      # against this list". It was not: nothing connected the path to the tools,
      # and the sentence was a coverage claim wider than the code. That is the
      # same shape as the defect below it, one level up.
      serverPath = "/bin";
      serverTools = pkgs: [ pkgs.busybox ];

      # 🔴 THE GO POD CARRIES `serverTools` PLUS CA ROOTS, AND THE EXTRA IS NOT
      # DECORATION. `serverTools` alone ships no `/etc`, so a container built from it has
      # NO CA bundle at any path Go's `crypto/x509` searches — and `internal/identity/jwks.go`
      # fetches a JWKS over `https` for the OIDC backend, so without roots that
      # fetch fails certificate verification on an image that otherwise starts, passes
      # health checks and serves. Same shape as the missing-`sh` defect `serverTools`
      # exists for: four pinned values agreeing over a pod that cannot do its documented
      # job.
      #
      # ⚠ SCOPE, STATED SO NOBODY READS THIS AS MORE THAN IT IS. What is built and
      # pinned here is the CLOSURE's presence in `contents` — which is what gives the
      # image an `/etc/ssl/certs`, and therefore the roots; see the measurement over
      # `goServerCaBundle` below, and note that the env var is NOT the mechanism. A live
      # JWKS fetch against a real issuer is NOT verified by anything in this repository —
      # it needs a pod, a network and an issuer, none of which a nix build has.
      #
      goServerTools = pkgs: serverTools pkgs ++ [ pkgs.cacert ];

      # 🔴 NAMED BY ABSOLUTE STORE PATH, AND `SSL_CERT_FILE` IS *NOT* WHAT MAKES THE
      # ROOTS REACHABLE — THAT IS MEASURED, AND IT RETRACTS WHAT THIS COMMENT USED TO
      # SAY. The retracted theory, written down rather than quietly replaced: "Go's
      # `crypto/x509` reads `$SSL_CERT_FILE` first and otherwise searches system
      # locations, NONE OF WHICH THIS IMAGE HAS, BECAUSE IT HAS NO `/etc` — so shipping
      # the closure without declaring the variable leaves the bundle unreachable."
      # Both halves of that are false for THIS image. `pkgs.cacert` in `contents` is
      # root-merged by `buildLayeredImage`, so the image DOES have an `/etc`, and it
      # holds `/etc/ssl/certs/ca-bundle.crt` as a symlink into the store. `/etc/ssl/certs`
      # is in Go's `certDirectories`, which `loadSystemRoots` walks IN ADDITION to
      # whatever `$SSL_CERT_FILE` names, and the symlink targets contain `/` so
      # `readUniqueDirectoryEntries` does not filter them out.
      #
      # Measured on the built image, uid 65532, with an `x509.SystemCertPool()` probe
      # built CGO-off by the pinned toolchain:
      #
      #   SSL_CERT_FILE as shipped here .................. 121 roots
      #   SSL_CERT_FILE unset ............................ 121 roots
      #   SSL_CERT_FILE = "/nonexistent/ca-bundle.crt" ... 121 roots
      #   positive control — the SAME binary in an image
      #   with no CA roots at all ........................   0 roots
      #
      # The control is what makes the 121 a measurement rather than a harness printing a
      # reassuring number: the probe can report zero.
      #
      # 🔴 SO THIS DECLARATION HAS NO MEASURABLE EFFECT TODAY, AND THAT IS WHAT IS
      # WRITTEN HERE RATHER THAN A FRESH MECHANISM TO JUSTIFY IT. It is KEPT anyway, for
      # one reason that is about the FAILURE DIRECTION and not about today's behaviour:
      # the directory fallback depends on two things this repository does not control —
      # Go's `certDirectories` list, and `buildLayeredImage` continuing to root-merge
      # `contents` into `/etc`. If either changes, an image WITHOUT this variable loses
      # its roots silently; an image with it does not. The cost is one env var whose
      # value is correct by construction, because it is interpolated from the same
      # `pkgs.cacert` that `goServerTools` puts in `contents` — which is also the only
      # thing a guard can honestly assert about it, since the third row above shows a
      # WRONG path here is behaviourally invisible.
      #
      # The store path rather than an `/etc/…` spelling for the same reason `Cmd` uses
      # one: the file is present because `contents` carries the closure, not because
      # anything arranged a filesystem layout around it.
      goServerCaBundle = pkgs: "${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt";

      # 🔴 AN ALLOWLIST FOR THE GO TREE, NOT AN EXCLUDE LIST: a working tree of this
      # repo holds store CONTENT (entry files) and caches that must never reach a
      # build artefact, and an exclude list ships whatever nobody thought to name.
      # Flake source is already git-filtered — untracked files are not copied — but
      # that is a property of how the source was FETCHED, not of this derivation, and
      # it does not hold for `nix build path:.`. (There were two filters while the
      # Python client and pod existed; theirs went with them.)
      #
      # 🔴 `tests/conformance/requests.json` IS IN THIS FILTER ON PURPOSE, AND IT
      # IS THE ONE NON-GO FILE HERE. `TestTheRouteLedgerMatchesTheConformance
      # Corpus` reads that list and compares it against the routes this server
      # dispatches, in BOTH directions — it is the in-process half of the guard
      # that closes the "a route added after the fixtures were recorded" blind
      # spot (`tests/conformance/README.md`). Leaving the file out would make the
      # package's own test run skip its most load-bearing guard, in a sandbox,
      # silently. A sandbox that pins a dimension cannot be read as coverage of
      # it — so the dimension is supplied instead.
      #
      # 🔴 AND `internal/report/testdata/reader_fixtures.json` IS HERE FOR EXACTLY THE
      # SAME REASON, WHICH IS WHY THE TWO SIT TOGETHER. That file is the retired ORACLE'S
      # OWN rendered bytes, FROZEN, for the report shapes the HTTP corpus cannot send — every
      # badge, the pagination branches, the search rungs, the difflib ratios — and
      # `TestTheRenderedBytesMatchTheORACLE…` is the differential gate over it.
      # Leaving it out would not skip quietly: the test calls `t.Fatalf`, so the
      # sandbox build would go RED. That is the good direction, and it is still worth
      # naming, because the failure would read as "the flake is broken" rather than
      # "the fixture is not in the filter". A `.json` suffix test was declined for the
      # reason the `.go` one below gives: it would say something wider than it means.
      onlyGo = pkgs: pkgs.lib.cleanSourceWith {
        src = ./.;
        name = "cairn-go-source";
        filter = path: type:
          let rel = pkgs.lib.removePrefix (toString ./. + "/") (toString path);
          in
          (type == "directory" && (
            rel == "cmd" || rel == "internal"
            || rel == "tests" || rel == "tests/conformance"
            # 🔴 THE DIRECTORY ROW IS REQUIRED FOR THE TWO FILE ROWS BELOW TO MEAN
            # ANYTHING, AND THAT IS MEASURED RATHER THAN REASONED. `cleanSourceWith`
            # never visits a path whose PARENT the filter rejected, so naming
            # `uiaudit/go.mod` while `uiaudit` itself was excluded allowed exactly
            # nothing — the filtered tree still held no such file. Verified by
            # materialising the filtered source and listing it.
            || rel == "uiaudit"
            # The example plugins' nested module, for the SAME reason as `uiaudit` above: the
            # directory row is what lets `plugins/go.mod` below exist in the filtered tree.
            || rel == "plugins"
            || pkgs.lib.hasPrefix "cmd/" rel || pkgs.lib.hasPrefix "internal/" rel
          ))
          || (rel == "go.mod")
          # 🔴 `go.sum` IS NAMED EXPLICITLY, AND ITS ABSENCE FROM THIS LIST WAS A
          # BUILD FAILURE RATHER THAN A SILENT ONE — which is the good direction and
          # still worth writing down. `buildGoModule` with a real `vendorHash` needs
          # the lock file to resolve the module graph, so a filter that carried
          # `go.mod` alone stops the fetch phase dead. It is spelled as its own row
          # for the reason the `.go` row below gives: a `go.*` glob would be an
          # allowlist that says something wider than it means.
          #
          # ⚠ AND IT IS READ BY A TEST, NOT ONLY BY THE FETCHER.
          # `internal/depspolicy` parses BOTH lock files and compares them against
          # each other and against its allowlist, so a sandbox build without this
          # row would fail that test for a reason that has nothing to do with the
          # tree — the same shape as `reader_fixtures.json` two rows down.
          || (rel == "go.sum")
          || (rel == "tests/conformance/requests.json")
          || (rel == "internal/report/testdata/reader_fixtures.json")
          # 🔴 AND A THIRD ONE, FOUND BY A RED SANDBOX BUILD RATHER THAN BY ANYONE
          # READING THE PARAGRAPH ABOVE. `internal/store/markersweep_test.go` is the
          # differential sweep behind `marker.go`'s narrowing ledger: it replays the
          # retired ORACLE's verdicts (FROZEN in that fixture) for every generated line
          # against two hand-rolled transcriptions of CPython regexes. Its fixture was first written to
          # `tests/fixtures/`, which this allowlist does not carry — so the sweep was
          # green on the dev host and RED here, which is the two-tier split the
          # comment above describes, arriving one commit after it was written. Moved
          # under the package it tests, like `reader_fixtures.json`, and named here
          # for the same reason: the dimension is supplied, not pinned away.
          || (rel == "internal/store/testdata/marker_oracle_sweep.json")
          # 🔴 AND A FOURTH, ADDED WITHOUT WAITING FOR THE RED BUILD THIS TIME — the
          # paragraph above is what made it predictable. `internal/store`'s
          # citation-id test replays the citation ids FROZEN at the retirement of the
          # Python implementation that recorded them — a contract pin, so a derivation
          # change that would orphan every id already printed goes red. 🔴 THE ALLOWLIST IS FILE-BY-FILE FOR FIXTURES: the
          # `hasPrefix "internal/"` row above is inside the `type == "directory"`
          # clause, so it carries the DIRECTORY and not the JSON inside it. A reader
          # who assumes a directory row covers its files gets the two-tier split the
          # row above paid for — green on the dev host, RED in the sandbox.
          || (rel == "internal/store/testdata/citation_ids.json")
          # 🔴 AND A FIFTH, FOR THE SAME REASON AND FROM THE SAME GENERATOR
          # DISCIPLINE. `internal/pytext`'s decode test replays CPython's own
          # `bytes.decode("utf-8", errors="replace")` answers over 82,176 inputs —
          # the differential that caught `DecodeUTF8Replace` emitting one U+FFFD per
          # invalid BYTE where CPython emits one per maximal SUBPART. Without this
          # row that test is green on the dev host and RED in the sandbox, which is
          # the two-tier split the three rows above each paid for once.
          || (rel == "internal/pytext/testdata/decode_replace.json")
          # 🔴 AND THE SYNTHETIC TRANSCRIPT WORLD, FOR THE SAME REASON: `internal/transcript`'s
          # shape ledger reads it, so without this row that test is green on the dev host and
          # RED in the sandbox. ONE file on purpose — the Go tests materialise the session
          # layout from it — so one row carries every session, subagent, blob and ledger.
          || (rel == "internal/transcript/testdata/synthetic_world.json")
          # 🔴 AND THE MEMO TRUST BOUNDARY'S HOSTILE CORPUS AND GOLDENS, FOR THE SAME REASON:
          # `internal/memo`'s tests read all four and REFUSE (t.Fatalf, naming this filter) when
          # one is absent, so without these rows the sandbox build goes red rather than passing
          # over nothing. Named file by file, like every fixture row above.
          || (rel == "internal/memo/testdata/hostile.json")
          || (rel == "internal/memo/testdata/golden/preview_one.golden")
          || (rel == "internal/memo/testdata/golden/preview_hostile.golden")
          || (rel == "internal/memo/testdata/golden/full_hostile.golden")
          # 🔴 AND THE LEAK GATE ITSELF, READ AS DATA. `internal/redact`'s containment test parses
          # leakscan's `credential` rule and its credential NEGATIVE_CONTROLS out of this file, so
          # the relation "every leakscan credential control is redacted" is pinned to the file
          # rather than to a copy — and without this row it is green on the dev host and RED here.
          || (rel == "tests/leakscan.py")
          # 🔴 AND THE REDACTOR'S FROZEN CLEAN-DAMAGE CORPUS, FOR THE SAME REASON: its budget test
          # reads these two files and REFUSES (t.Fatalf, naming this filter) when they are absent,
          # so without these rows the sandbox build goes red rather than passing over nothing.
          || (rel == "internal/redact/testdata/budget_corpus_repo.txt")
          || (rel == "internal/redact/testdata/budget_corpus_go.txt")
          # 🔴 AND THE BROWSER SURFACE'S STYLESHEET, WHICH IS `//go:embed`ed AND THEREFORE
          # A COMPILE-TIME INPUT RATHER THAN A FIXTURE. `internal/ui/stylesheet.go` embeds
          # `app.css`; a filtered tree without it does not fail a test, it fails to
          # COMPILE, so every Go derivation here would go red at once. Named explicitly
          # for the reason the `.go` row below gives — a `.css` suffix rule would be an
          # allowlist that says something wider than it means.
          #
          # ⚠ `tailwind.css` IS DELIBERATELY *NOT* HERE, AND AN EARLIER DRAFT CARRIED IT.
          # That draft's `uiStylesheet` built from this filtered tree because the generator
          # SCANNED the `.go` files — so the sandbox needed both the source and everything
          # the scan read. The scan was removed (see `internal/ui/tailwind.css` for the
          # measurement that forced it), the generator now takes exactly one file, and that
          # file reaches the derivation as its own path literal. Adding it back here would
          # be a row nothing reads.
          || (rel == "internal/ui/app.css")
          # 🔴 AND THE SCOPE PAGE'S FILTER SCRIPT, FOR `app.css`'s REASON EXACTLY:
          # `internal/ui/script.go` `//go:embed`s it, so a filtered tree without it fails
          # to COMPILE rather than failing a test. Named, never a `.js` suffix rule.
          || (rel == "internal/ui/filter.js")
          # 🔴 AND THE INSTALLABLE SURFACE'S ICONS, FOR `app.css`'s REASON: `internal/ui/pwa.go`
          # `//go:embed`s `variants.json` and every PNG. The PNG names are DERIVED from
          # `variants.json` (`uiIconFiles`), the same list `uiIcons` renders and `pwa.go` reads —
          # never a `.png` suffix rule, and never a third hand-kept list of the set.
          || (rel == "internal/ui/icons/variants.json")
          || builtins.elem rel (map (f: "internal/ui/icons/" + f) uiIconFiles)
          # 🔴 AND S4'S THREE EMBEDDED INPUTS, FOR THE SAME REASON: `pwa.go` `//go:embed`s the second
          # script and the install screenshots. The PNG names are DERIVED from `screenshots.json`
          # (`uiScreenshotFiles`), the list `uiaudit -screenshots` captures and `pwa.go` reads.
          || (rel == "internal/ui/pwa.js")
          # 🔴 AND THE JOIN PAGE'S FRAGMENT SCRIPT, FOR `filter.js`'s REASON: `internal/ui/join.go`
          # `//go:embed`s it, so a filtered tree without it fails to COMPILE.
          || (rel == "internal/ui/join.js")
          || (rel == "internal/ui/screenshots/screenshots.json")
          || builtins.elem rel (map (f: "internal/ui/screenshots/" + f) uiScreenshotFiles)
          # 🔴 THE NESTED MODULE'S TWO LOCK FILES, AND NOTHING ELSE FROM THAT
          # DIRECTORY. `internal/depspolicy`'s
          # `TestTheNestedModuleSetIsExactlyTheAllowlist` walks the tree for
          # `go.mod` files and compares BOTH lock files against a declared
          # allowlist, failing on grow or shrink — which is what closes the
          # nested-module escape its package doc describes. That test runs inside
          # these derivations, so without these two rows it would read a tree with
          # zero nested modules and report "the set SHRANK": red for a reason that
          # has nothing to do with the code. The test REFUSES rather than skipping
          # in that case and names this filter, because a comparison against an
          # absent operand reports SAME rather than MISSING.
          #
          # ⚠ THE `.go` FILES UNDER `uiaudit/` ARE DELIBERATELY STILL EXCLUDED, and
          # the asymmetry is the whole point of the arrangement. Nothing in any nix
          # derivation builds that module — it is not a package, not an output and
          # not on a deploy path — so shipping its sources into a sandbox that
          # cannot build them would add `chromedp` to every derivation's source
          # closure for no gain. What these rows buy is that the LEDGER over that
          # module is checkable here, which makes it a build failure rather than an
          # advisory tick.
          || (rel == "uiaudit/go.mod")
          || (rel == "uiaudit/go.sum")
          # 🔴 AND THE PLUGINS MODULE'S `go.mod`, FOR THE SAME LEDGER. It has NO `go.sum` — it is
          # STDLIB-ONLY, which the ledger declares and checks — so there is no second row; its `.go`
          # files stay out of these derivations like `uiaudit`'s (`packages.cairn-summary` builds
          # them from their own source).
          || (rel == "plugins/go.mod")
          # A `.go` file only under the two directories this module is made of. A
          # bare suffix test would also carry a stray `.go` anywhere in the tree,
          # which is an allowlist that says something wider than it means.
          || ((pkgs.lib.hasPrefix "cmd/" rel || pkgs.lib.hasPrefix "internal/" rel)
              && pkgs.lib.hasSuffix ".go" rel);
      };

      # 🔴 THE GO TOOLCHAIN IS PINNED THE SAME WAY THE INTERPRETER IS, AND FOR
      # THE SAME REASON. `pkgs.go` follows nixpkgs and is **1.27.4** against the
      # pinned lock, while `go.mod` declares 1.26 and the tests run under
      # 1.26.11 — so the default would have built the server under a compiler
      # nothing in this repo had ever run the tests under, and a lock bump would
      # move it again silently. That is the exact shape of the defect
      # `pkgs.python3` produced here before the interpreter was pinned. Move
      # this, `go.mod`'s `go` directive and the CI job's `go-version` together or
      # not at all.
      #
      # 🔴 AND IT IS `buildGo126Module`, NOT `buildGoModule` WITH THE COMPILER IN
      # `nativeBuildInputs`. That spelling was tried and is a NO-OP for the
      # pin: `buildGoModule` uses the `go` from its OWN scope, so the build
      # fetched 1.26.7 while the derivation advertised 1.25 in its inputs —
      # a pin that reads as one and is not.
      #
      # ⚠ `go_1_26` TRACKS A SERIES, NOT A PATCH RELEASE. Measured against this
      # lock it is exactly 1.26.11, the version the tests ran under; the property
      # this pin holds is "the MINOR version", which is what a language-version
      # skew would break.
      buildGoPinned = pkgs: pkgs.buildGo126Module;

      # 🔴 ONE BINDING, READ BY ALL THREE GO DERIVATIONS, BECAUSE THERE IS ONE
      # MODULE. Three literals would be three chances for one to go stale, and a
      # stale vendor hash is a build failure whose message points at the derivation
      # rather than at the `go.mod` change that caused it.
      #
      # ⚠ IT COVERS `cairn-go` AND `cairn-server-go` TOO, NEITHER OF WHICH IMPORTS
      # ANYTHING THIRD-PARTY. That is the cost of one module rather than three, and
      # it is accepted rather than worked around: a second module for the UI would
      # split `internal/` in two and put a version skew between the renderer the pod
      # links and the one the CLI links, which is the exact failure `internal/report`
      # being ONE package exists to prevent.
      #
      # To move it: change the dependency, set this to
      # `lib.fakeHash`, run `nix build .#cairn-ui`, and copy the hash nix prints.
      goVendorHash = "sha256-x06/IC+OVtpSpEYKqHW4PPnLTvyWli/oRC11eP/bqhY=";

      # 🔴 THIS USED TO BE `vendorHash = null`, AND THE SENTENCE THAT STOOD HERE —
      # "this is the line that makes a new dependency a build FAILURE rather than a
      # silent addition to the serving path" — IS NO LONGER TRUE OF ANY LINE IN THIS
      # FILE. It is written out rather than deleted because a maintainer who
      # remembers the old guarantee has to be told where it went, not left to infer
      # that nothing replaced it.
      #
      # `internal/ui` renders HTML with `maragu.dev/gomponents`, there is ONE module,
      # and so all three Go derivations carry a real vendor hash — including the two
      # that import nothing third-party and pay it anyway. That loss was an operator
      # decision, taken explicitly.
      #
      # 🔴 WHERE THE REFUSAL LIVES NOW: `internal/depspolicy`, whose package doc is
      # the ONE place it is stated. Not restated here — that comment already had five
      # copies and this was one of them.
      #
      # What this file contributes to it, and the reason the pointer is here at all:
      # every Go derivation below DEPENDS ON `mkGoModuleTests`, whose `checkPhase` is
      # `go vet ./...` then `go test ./...` over the whole module, so the policy's tests
      # run in the PACKAGE build a consumer makes rather than only in CI. That is what
      # makes an import-ban failure a BUILD failure for anyone building through nix —
      # the same consequence `vendorHash = null` had, which is the strongest thing that
      # can be said for the replacement and is said in full over there.
      #
      # ⚠ A VENDOR HASH IS NOT A DEPENDENCY GATE AND MUST NOT BE READ AS ONE. It
      # pins the BYTES of whatever the module graph resolves to; it says nothing
      # about which modules are in that graph, and adding one just changes the hash.
      #
      # 🔴 THE ROOT MODULE'S TESTS, ONCE — AND EVERY GO PACKAGE BELOW DEPENDS ON THIS
      # DERIVATION, SO NONE OF THEM CAN BUILD WHILE IT IS RED. Each package used to carry
      # this `checkPhase` itself, and because every one of them spelled out the WHOLE
      # module (`./...`), the same suite ran four times per `nix` CI job (measured on
      # main run 39002177385: `cairn-server`, `cairn-ui`, `cairn-go`, `cairn-capture`,
      # 52-61 s each) and twice more per `publish-image` run. One store path, so nix runs
      # it once per build and reuses it for every package that names it.
      #
      # ⚠ THE PACKAGES REFERENCE IT AS AN ATTRIBUTE (`moduleTests`), WHICH MAKES IT A BUILD
      # INPUT AND NOTHING MORE: it reaches no installed output and no closure. A consumer
      # building any one package still builds this first — the property the block above
      # leans on — and a substituted package is substituted exactly as before.
      mkGoModuleTests = pkgs: (buildGoPinned pkgs) {
        pname = "cairn-go-module-tests";
        inherit version;
        src = onlyGo pkgs;
        vendorHash = goVendorHash;

        # Nothing to compile or install beyond what the check phase builds for itself.
        buildPhase = ''
          runHook preBuild
          runHook postBuild
        '';

        # 🔴 THE UNIT TESTS RUN IN THE BUILD, NOT ONLY IN `checks`. A consumer
        # that pins this flake builds the PACKAGE and never runs
        # `nix flake check`, so a broken token parser or a broken tar writer
        # would otherwise reach a machine — and `checks` is also where a
        # `--no-link` CI job is easiest to forget. (Every package below depends on
        # this derivation, which is how "in the build" still holds.)
        doCheck = true;
        # 🔴 `gitMinimal` FOR THE CHECK PHASE ONLY: the client read
        # ledger's tests (S11) run a bare `recall` whose scope `--repo .` derives by invoking `git`
        # by bare name, so without it the sandbox failed them on `exec: "git": not found`. It
        # reaches no installed output; the wrappers' PATH is decided separately below.
        nativeCheckInputs = [ pkgs.gitMinimal ];

        # 🔴 `go test ./...`, SPELLED OUT, BECAUSE THE DEFAULT CHECK PHASE
        # HONOURS `subPackages` AND THAT MADE IT VACUOUS. MEASURED: with
        # `subPackages = [ "cmd/cairn-server" ]` and `doCheck = true`, the build
        # log read
        #
        #     Running phase: checkPhase
        #     ?  github.com/ZacxDev/cairn/cmd/cairn-server  [no test files]
        #     Running phase: installPhase
        #
        # — a GREEN check phase that ran ZERO tests, because every test in this
        # module LIVED under `internal/` at the time and `subPackages` had scoped
        # the test walk to the one directory that had none. That is the reassuring
        # zero this repository keeps finding, arriving through a build option whose
        # only documented job is to narrow what gets INSTALLED.
        #
        # ⚠ `cmd/cairn-server` HAS TESTS NOW, and that makes the trap WORSE rather
        # than better: the same narrowing would today run one package and report a
        # plausible-looking PASS line, so the tell that made it visible — the
        # `[no test files]` line quoted above — is gone.
        #
        # `go vet` is here too: it is the cheapest check that reads the code
        # rather than running it, and a printf-shaped mistake in a refusal
        # message is a refusal the goldens would catch much later.
        checkPhase = ''
          runHook preCheck
          go vet ./...
          go test ./...
          runHook postCheck
        '';

        installPhase = ''
          runHook preInstall
          mkdir -p $out
          echo "go vet ./... && go test ./... passed for ${version}" > $out/passed
          runHook postInstall
        '';
      };

      mkGoServer = pkgs: (buildGoPinned pkgs) {
        pname = "cairn-server";
        inherit version;
        src = onlyGo pkgs;
        vendorHash = goVendorHash;

        subPackages = [ "cmd/cairn-server" ];

        # 🔴 NO `checkPhase` HERE: the module's tests are `mkGoModuleTests`, a build input of
        # this package, so this cannot build while they are red. Re-enabling `doCheck` with
        # the DEFAULT check phase would bring back the `subPackages`-narrowed walk that block
        # describes; re-enabling it spelled out would run the whole suite a second time.
        doCheck = false;
        moduleTests = mkGoModuleTests pkgs;

        meta = with pkgs.lib; {
          description = "The cairn store API server";
          homepage = "https://github.com/ZacxDev/cairn";
          license = licenses.mit;
          mainProgram = "cairn-server";
          platforms = platforms.unix;
        };
      };

      # 🔴 THE GO CLIENT IS `packages.default`/`apps.default` — AND SINCE THE PYTHON CLIENT WAS
      # RETIRED, THE ONLY CLIENT. The cutover came first (below) and the retirement later, as
      # two separate decisions.
      #
      # 🔴 WHAT LICENSED THE FLIP WAS AN OPERATOR DECISION, NOT A GREEN GATE — RECORDED HERE
      # SO NOBODY RE-DERIVES IT FROM THE GATE. An earlier draft took the flip on exactly that
      # reading ("the gate held, so the default can move") and was REVERTED; the gate being
      # green has never licensed this and still does not, however green it gets. The decision
      # was taken after residual 8 closed, which removed the flip's one MEASURED blocker: on a
      # host with more than one instance configured, every read verb — `cairn doctor`
      # included, the quickstart this repository's own README recommends — refused at exit 11.
      # The read verbs route now and that guard is deleted. That closure is a PRECONDITION,
      # not the licence.
      #
      # ⚠ THE FLIP WIDENED THE CLI CONTRACT: `cairn -verbs` and `cairn -exit-codes` exit 0 with a
      # table on stdout here where the retired Python client's argparse exited 2 with `usage:`.
      # `README.md` documents both flags as public surface.
      #
      # 🔴 `gitMinimal` ON THE WRAPPER'S PATH.
      # The client invokes `git` by BARE NAME to derive a repo's scope
      # (`internal/client/reposcope.go`), so a package that did not carry its own answer
      # would inherit whatever the caller's PATH holds — and `cairn recall` with no `--scope`
      # would fail differently on two machines. `gitMinimal`, not `git`: the only invocations
      # are two `rev-parse`s, and full `git` drags perl's CGI/libwww stack.
      mkGoClient = pkgs: (buildGoPinned pkgs) {
        pname = "cairn-go";
        inherit version;
        src = onlyGo pkgs;
        vendorHash = goVendorHash;

        subPackages = [ "cmd/cairn" ];

        nativeBuildInputs = [ pkgs.makeWrapper ];

        # 🔴 THE UNIT TESTS RUN IN THE BUILD — as `mkGoModuleTests`, a build input of this
        # package; see that block for why `doCheck` here stays off.
        doCheck = false;
        moduleTests = mkGoModuleTests pkgs;

        postInstall = ''
          wrapProgram $out/bin/cairn \
            --prefix PATH : ${pkgs.lib.makeBinPath [ pkgs.gitMinimal ]}
        '';

        meta = with pkgs.lib; {
          description = "The cairn client";
          homepage = "https://github.com/ZacxDev/cairn";
          license = licenses.mit;
          mainProgram = "cairn";
          platforms = platforms.unix;
        };
      };

      # 🔴 THE TRANSCRIPT CAPTURE AGENT (S2 of the transcripts/plugins plan) — A SEPARATE BINARY,
      # NOT A `cairn` VERB, because it reads every session transcript on its host and the reader
      # installed everywhere should not. It is under the import ban (`internal/depspolicy`'s
      # `LinkedBinaryRoots`), and it depends on `mkGoModuleTests` like the other Go derivations,
      # so it cannot build while the module's tests are red. `--run` (S3b) uploads over the capture/v1 contract — to an instance that is
      # armed; every instance is unarmed today (O16) and answers 503, which the agent holds on.
      # ⚠ NO `opencode` ON ITS PATH, deliberately: it runs `opencode export` by bare name, and the
      # answer has to be the opencode the host's sessions were written by — a pinned copy here
      # could read a different database version than the one in use.
      #
      # 🔴 `gitMinimal` ON THE WRAPPER'S PATH, FOR THE CLIENT'S REASON: a session that recorded no
      # scope is placed by the repo it ran in, derived through `internal/client/reposcope.go`, which
      # invokes `git` by BARE NAME (two `rev-parse`s and `remote get-url`). A user timer's PATH is
      # thin; without its own git the agent could not ask, and every such session would wait on
      # the default instance until one appeared. git, unlike opencode, has no database version to
      # agree with.
      mkGoCapture = pkgs: (buildGoPinned pkgs) {
        pname = "cairn-capture";
        inherit version;
        src = onlyGo pkgs;
        vendorHash = goVendorHash;
        subPackages = [ "cmd/cairn-capture" ];
        nativeBuildInputs = [ pkgs.makeWrapper ];
        postInstall = ''
          wrapProgram $out/bin/cairn-capture \
            --prefix PATH : ${pkgs.lib.makeBinPath [ pkgs.gitMinimal ]}
        '';
        # The module's tests: `mkGoModuleTests`, a build input (see that block).
        doCheck = false;
        moduleTests = mkGoModuleTests pkgs;
        meta = with pkgs.lib; {
          description = "The cairn session-transcript capture agent (redacts on the host; uploads nothing yet)";
          homepage = "https://github.com/ZacxDev/cairn";
          license = licenses.mit;
          mainProgram = "cairn-capture";
          platforms = platforms.unix;
        };
      };

      # 🔴 EXAMPLE PLUGIN A — SESSION SUMMARIES (S9 of the transcripts/plugins plan). A SEPARATE
      # BINARY IN A NESTED, STDLIB-ONLY MODULE (`plugins/`): it holds a model provider's key and reads
      # transcripts, so nothing it imports may reach the pod and nothing the pod imports reaches it.
      # Built from `plugins/` ALONE — the module requires nothing, not even the parent, which
      # `internal/depspolicy`'s nested-module ledger checks — so `vendorHash = null` is EXACT here
      # rather than the hole it was for the root module: a `require` appearing would fail this build
      # (no vendor hash to fetch it under) as well as that ledger. `mkPluginModuleTests` runs the
      # module's own suite against the in-process fake provider and fake pod. A one-shot run for a user timer;
      # the manifest the operator registers ships beside it in `share/`.
      #
      # 🔴 EXAMPLE PLUGIN B — CLICKUP TICKET MATCHING (S10) — IS THE SAME DERIVATION WITH ANOTHER NAME:
      # one module, one source filter, and BOTH packages depend on the ONE `mkPluginModuleTests` run of
      # the WHOLE module's suite, so the code the two plugins share (`plugins/internal/…`) cannot pass
      # for one and fail for the other. `gitMinimal` is a CHECK input only: plugin B's suite runs the real `git` over a repository it
      # creates (and FAILS rather than skips without one); the installed binary takes its `git` and its
      # GitHub CLI from the operator's own PATH, by flag.
      onlyPlugins = pkgs: pkgs.lib.cleanSourceWith {
        src = ./.;
        name = "cairn-plugins-source";
        filter = path: type:
          let rel = pkgs.lib.removePrefix (toString ./. + "/") (toString path);
          in rel == "plugins" || pkgs.lib.hasPrefix "plugins/" rel;
      };
      # The plugins module's suite, ONCE, for both plugin packages — `mkGoModuleTests`'s shape
      # and reason, one module over (`go test ./...` spelled out, never narrowed by `subPackages`).
      mkPluginModuleTests = pkgs: (buildGoPinned pkgs) {
        pname = "cairn-plugins-module-tests";
        inherit version;
        src = onlyPlugins pkgs;
        modRoot = "plugins";
        vendorHash = null;
        buildPhase = ''
          runHook preBuild
          runHook postBuild
        '';
        doCheck = true;
        nativeCheckInputs = [ pkgs.gitMinimal ];
        checkPhase = ''
          runHook preCheck
          go vet ./...
          go test ./...
          runHook postCheck
        '';
        installPhase = ''
          runHook preInstall
          mkdir -p $out
          echo "go vet ./... && go test ./... passed for the plugins module at ${version}" > $out/passed
          runHook postInstall
        '';
      };
      mkPlugin = pkgs: name: description: (buildGoPinned pkgs) {
        pname = "cairn-${name}";
        inherit version;
        src = onlyPlugins pkgs;
        modRoot = "plugins";
        vendorHash = null;
        subPackages = [ name ];
        doCheck = false;
        moduleTests = mkPluginModuleTests pkgs;
        postInstall = ''
          mv "$out/bin/${name}" "$out/bin/cairn-${name}"
          install -Dm444 ${name}/manifest.json "$out/share/cairn-${name}/manifest.json"
        '';
        meta = with pkgs.lib; {
          inherit description;
          homepage = "https://github.com/ZacxDev/cairn";
          license = licenses.mit;
          mainProgram = "cairn-${name}";
          platforms = platforms.unix;
        };
      };
      mkSummaryPlugin = pkgs: mkPlugin pkgs "summary"
        "cairn example plugin A: continuous session summaries through the plugin API";
      mkClickupPlugin = pkgs: mkPlugin pkgs "clickup"
        "cairn example plugin B: ClickUp ticket edges and suggestions through the plugin API (reads ClickUp, never writes to it)";

      # 🔴 THE BROWSER SURFACE, AND THE ONLY ARTEFACT HERE THAT LINKS A THIRD-PARTY
      # MODULE. `cmd/cairn-ui` carries the entries page, cookie sessions with a
      # sign-in pair, a GitHub sign-in through the operator's GoTrue, one static
      # stylesheet and the SHARE FLOW — over one authentication chain and one
      # rendering path.
      #
      # ⚠ IT IS PUBLISHED AND IT IS DEPLOYED, AND THIS COMMENT HAS NOW BEEN WRONG
      # ABOUT THAT IN EVERY DIRECTION IT COULD BE. It said "and no image wraps it",
      # which died when `packages.ui-image` landed. It then said "It is DEPLOYED BY
      # NOTHING — saying so is part of the change", with a ⚠ re-affirming that of the
      # two claims "only the second still holds". Both halves are false now: the image
      # is pushed by `.github/workflows/publish-image.yml`, which then proves it
      # pullable with no credentials, and a manifest in the operator's GitOps
      # repository points a pod at it. ⚠ A third sentence here was retired earlier for
      # cross-referencing `cmd/cairn-server`'s doc comment — and the lesson generalises
      # to this very block: a claim about what DEPLOYS an artefact is a claim about a
      # repository nothing in this file can see.
      #
      # ⚠ AND THE PHASE COUNT IS GONE FROM THIS BLOCK, ELEVEN LINES ABOVE THE SENTENCE
      # THAT SAYS IT IS NOT REPEATED ANYWHERE. It read "now carries three phases" while
      # the paragraph below said "THE PHASE COUNT IS NOT REPEATED AS A NUMBER ANYWHERE
      # ELSE HERE" — the count and its own prohibition, in one comment. It said "PHASE
      # A: one page" through two phases before that. `ui.DeclaredRouteLedger()` is the
      # count that cannot go stale; this block names what the surface DOES.
      #
      # 🔴 NO `gitMinimal` ON A WRAPPER, AND THE ABSENCE IS DELIBERATE RATHER THAN
      # FORGOTTEN. `packages.cairn` and `packages.cairn-go` carry one because their
      # code invokes `git` by BARE NAME to derive a repo's scope
      # (`internal/client/reposcope.go`), so a package without its own answer would
      # behave differently on two machines. This binary has no repo, no cwd that
      # means anything, and imports neither `internal/client` nor anything that
      # shells out — it reads a store root it is told about. A wrapper here would be
      # a PATH entry with no caller, which is the shape this repository refuses
      # elsewhere as exported API with no consumer.
      #
      # ⚠ ITS TESTS ARE THE MODULE'S TESTS: `mkGoModuleTests` runs `go test ./...` once,
      # and this package, the pod and the client all depend on that one run.
      mkGoUI = pkgs: (buildGoPinned pkgs) {
        pname = "cairn-ui";
        inherit version;
        src = onlyGo pkgs;
        vendorHash = goVendorHash;

        subPackages = [ "cmd/cairn-ui" ];

        doCheck = false;
        moduleTests = mkGoModuleTests pkgs;

        meta = with pkgs.lib; {
          description = "The cairn browser surface: entries page, sign-in (credential form and GitHub), share flow; published and deployed";
          homepage = "https://github.com/ZacxDev/cairn";
          license = licenses.mit;
          mainProgram = "cairn-ui";
          platforms = platforms.unix;
        };
      };

      # 🔴 THE BROWSER SURFACE'S STYLESHEET IS BUILD OUTPUT, AND THIS IS THE BUILD.
      # `internal/ui/tailwind.css` is the source; `internal/ui/app.css` is what
      # `internal/ui/stylesheet.go` embeds and what `handleStylesheet` serves. The two
      # are kept in step by `checks.ui-stylesheet-is-current`, which runs this and
      # compares — so the discipline is the one `reader_fixtures.json` carries:
      # REGENERATE AND DIFF, never hand-edit the output.
      #
      # ⚠ THE TAILWIND VERSION IS WHATEVER THE PINNED `nixpkgs` CARRIES, AND THAT IS A
      # DIMENSION THIS DERIVATION DOES NOT CONTROL. A `nixpkgs` bump that moves the CLI
      # will change the generated bytes and turn the check red until somebody
      # regenerates — which is the honest failure (the tree really is stale) rather
      # than a spurious one, and it is the same trade the pinned interpreter and the
      # pinned Go toolchain make. What it is NOT is a reason to relax the check into a
      # substring match: a comparison that tolerates a different Tailwind would tolerate
      # a hand-edit too, which is the whole thing it exists to refuse.
      #
      # 🔴 ITS INPUT IS EXACTLY ONE FILE, AND THAT IS THE REPRODUCIBILITY ARGUMENT RATHER
      # THAN A TIDINESS ONE. `tailwind.css` carries `source(none)` and declares no
      # `@source`, so nothing is scanned and the output is a pure function of these bytes
      # plus the pinned CLI. Whatever else is in the tree — a developer's full checkout, a
      # filtered sandbox source, a stray file — cannot change the answer.
      #
      # ⚠ AN EARLIER DRAFT BUILT FROM `onlyGo` BECAUSE THE GENERATOR SCANNED THE `.go`
      # FILES, AND THE DRAFT'S OWN COMMENT ARGUED THAT WAS THE SAFE CHOICE. It was not:
      # Tailwind's extractor reads COMMENTS as readily as code, this package's comments are
      # dense by house rule, and six utilities were generated out of ordinary English with
      # no class literal anywhere. The consequence was a comment-only commit turning the
      # check below RED with a message blaming a hand-edit that never happened. The scan is
      # gone; the measurement is in `internal/ui/tailwind.css`.
      uiStylesheet = pkgs: pkgs.runCommand "cairn-ui-app.css"
        { nativeBuildInputs = [ pkgs.tailwindcss_4 ]; } ''
        cp ${./internal/ui/tailwind.css} ./tailwind.css
        tailwindcss -i ./tailwind.css -o "$out"
      '';

      # 🔴 THE INSTALLABLE SURFACE'S ICONS ARE BUILD OUTPUT TOO, AND `variants.json` IS THE ONE
      # LIST (plan decision 3). Every variant × kind is rendered from a committed SVG template
      # with the variant's colours substituted, by resvg — no text in either template, so no
      # font, so no fontconfig dimension. `internal/ui/pwa.go` embeds the committed PNGs and
      # reads the SAME json; `checks.ui-icons-are-current` re-renders here and byte-compares.
      #
      # 🔴 THAT COMPARISON IS ALSO THE LEAK GATE FOR THESE FILES. `tests/leakscan.py` skips a
      # binary by name, so a PNG is invisible to it; what keeps one free of anything private is
      # that it must EQUAL this derivation's output, whose only inputs are the two templates and
      # the json — text, and scanned. A hand-made icon cannot pass the check.
      #
      # ⚠ THE RESVG VERSION IS WHATEVER THE PINNED `nixpkgs` CARRIES — `uiStylesheet`'s trade
      # exactly: a bump that changes the rendered bytes turns the check red until somebody
      # regenerates, which is the honest failure.
      uiIconSpec = builtins.fromJSON (builtins.readFile ./internal/ui/icons/variants.json);
      uiIconFiles = builtins.concatMap
        (v: map (k: "${v.name}-${k.kind}.png") uiIconSpec.kinds)
        uiIconSpec.variants;
      uiIcons = pkgs: pkgs.runCommand "cairn-ui-icons"
        { nativeBuildInputs = [ pkgs.resvg pkgs.gnused pkgs.gnugrep ]; } ''
        mkdir -p "$out"
        ${pkgs.lib.concatMapStrings (v: pkgs.lib.concatMapStrings (k: ''
          sed -e 's/@BACKGROUND@/${v.background}/g' -e 's/@STONE@/${v.stone}/g' \
            -e 's/@SHADE@/${v.shade}/g' ${./internal/ui/icons + "/${k.template}"} > ./${v.name}-${k.kind}.svg
          # A placeholder that survived substitution would render as black, silently.
          if grep -q '@[A-Z]*@' ./${v.name}-${k.kind}.svg; then
            echo "FAIL: ${v.name}-${k.kind}.svg still carries a placeholder" >&2
            exit 1
          fi
          resvg -w ${toString k.px} -h ${toString k.px} ./${v.name}-${k.kind}.svg "$out/${v.name}-${k.kind}.png"
        '') uiIconSpec.kinds) uiIconSpec.variants}
      '';

      # buildUIIcons writes the rendered icons into the WORKING TREE, for `buildUIStylesheet`'s
      # reason: the output has to be committed. It replaces every PNG in the directory, so a
      # variant REMOVED from `variants.json` loses its files rather than leaving an orphan that
      # `TestTheEmbeddedIconSetIsExactlyVariantsTimesKinds` would then refuse.
      buildUIIcons = pkgs: pkgs.writeShellApplication {
        name = "build-ui-icons";
        text = ''
          root="''${1:-$PWD}"
          dir="$root/internal/ui/icons"
          if [ ! -f "$dir/variants.json" ]; then
            echo "no $dir/variants.json — run this from the repository root, or pass the root as \$1" >&2
            exit 1
          fi
          rm -f "$dir"/*.png
          n=0
          for f in ${uiIcons pkgs}/*.png; do
            install -m 0644 "$f" "$dir/"
            n=$((n + 1))
          done
          echo "wrote $n icon(s) into $dir"
        '';
      };

      # 🔴 THE INSTALL SCREENSHOTS ARE BUILD OUTPUT OF THE SYNTHETIC WORLD (plan decision 16, O7), AND
      # `screenshots.json` IS THE ONE LIST — `internal/ui/pwa.go` embeds it, `uiaudit -screenshots`
      # captures it, and this file reads it for the `onlyGo` names. `uiScreenshots` builds `cairn-ui`
      # and `uiaudit`, boots the walk's own world (`tests/reader_fixtures.py`'s builder) on loopback
      # INSIDE the sandbox with no network, signs in through the real form and captures each entry with
      # the pinned nixpkgs chromium under a PINNED font set. `checks.ui-screenshots-are-current`
      # re-captures and byte-compares, and it is the leak gate for these binaries exactly as
      # `ui-icons-are-current` is for the icons: a picture that is not what the synthetic world renders
      # cannot pass.
      #
      # ⚠ THE CHROMIUM, THE FONTS AND THE GO TOOLCHAIN ARE WHATEVER THE PINNED `nixpkgs` CARRIES —
      # `uiStylesheet`'s trade: a bump that moves the pixels turns the check red until somebody
      # regenerates. ⚠ AND BYTE-IDENTITY ACROSS TWO HOSTS IS A MEASUREMENT, NOT AN ASSUMPTION: if the
      # CI host and a developer host ever disagree on the same inputs, the plan's remedy is to compare
      # decoded pixels at zero tolerance instead, and to say so here.
      uiScreenshotSpec = builtins.fromJSON (builtins.readFile ./internal/ui/screenshots/screenshots.json);
      uiScreenshotFiles = map (s: "${s.name}.png") uiScreenshotSpec.screenshots;

      # The uiaudit harness, as a nix build. Its module is NESTED (`uiaudit/go.mod`, with
      # `replace github.com/ZacxDev/cairn => ..`), which is what keeps chromedp out of the root
      # module's graph — so this derivation carries the root module's `internal/` and lock files
      # beside it and builds from `modRoot = "uiaudit"`.
      #
      # 🔴 `proxyVendor`, NOT A PLAIN VENDOR HASH, AND THE REASON IS THE `replace`: `go mod vendor`
      # COPIES a directory-replaced module's packages into `vendor/`, so a plain vendor hash would
      # cover the root module's own source and move on every commit. `proxyVendor` hashes the
      # downloaded module cache instead, where a directory replacement does not appear.
      #
      # To move it: change a `uiaudit/go.mod` dependency, set this to `lib.fakeHash`, build
      # `.#uiaudit`, and copy the hash nix prints.
      uiauditVendorHash = "sha256-JuUCBkuw8rOxxVCu20/OwKWhkIKNwHvoX0HqL2S9S7I=";
      uiauditSrc = pkgs: pkgs.lib.cleanSourceWith {
        src = ./.;
        name = "cairn-uiaudit-source";
        filter = path: type:
          let rel = pkgs.lib.removePrefix (toString ./. + "/") (toString path);
          in
          rel == "go.mod" || rel == "go.sum"
          || rel == "internal" || pkgs.lib.hasPrefix "internal/" rel
          || rel == "uiaudit" || pkgs.lib.hasPrefix "uiaudit/" rel;
      };
      mkUiaudit = pkgs: (buildGoPinned pkgs) {
        pname = "uiaudit";
        inherit version;
        src = uiauditSrc pkgs;
        modRoot = "uiaudit";
        proxyVendor = true;
        vendorHash = uiauditVendorHash;
        # Its tests drive a browser over a booted pod; `uiaudit/run.sh` and CI's uiaudit job run them.
        doCheck = false;
      };

      # The screenshot generator's data input: `tests/reader_fixtures.py` (a builder with no imports
      # beyond the standard library) and the FROZEN fixture file whose `scopes`/`entries` it
      # materialises — text, scanned by `tests/leakscan.py`, and NOTHING else from the tree. (Until
      # the Python oracle was retired the builder DEFINED the world itself and needed `lib/` and
      # `server/server.py` beside it; the world was carried over byte-for-byte into the fixture.)
      #
      # 🔴 `renameScope` IS THE PROVENANCE CONTROL'S HOOK, NOT A FEATURE: it renames one fixture scope
      # in the copied fixture, and `checks.ui-screenshots-are-current` requires the render to CHANGE
      # under it — so "the committed bytes equal the derivation" is a claim about the fixture world
      # rather than about a picture that would look the same whatever the fixture said.
      uiScreenshotFixture = pkgs: renameScope: pkgs.runCommand "cairn-ui-screenshot-fixture"
        { nativeBuildInputs = [ pkgs.gnused pkgs.gnugrep ]; } ''
        mkdir -p "$out/tests" "$out/internal/report/testdata"
        cp ${./tests/reader_fixtures.py} "$out/tests/reader_fixtures.py"
        cp ${./internal/report/testdata/reader_fixtures.json} "$out/internal/report/testdata/reader_fixtures.json"
        chmod -R u+w "$out"
        ${pkgs.lib.optionalString renameScope ''
          f="$out/internal/report/testdata/reader_fixtures.json"
          n=$(grep -c 'alpha-notes' "$f" || true)
          if [ "$n" = 0 ]; then
            echo "FAIL (could not vouch): the provenance control's scope 'alpha-notes' is not in the fixture" >&2
            exit 2
          fi
          sed -i 's/alpha-notes/alpha-renamed/g' "$f"
        ''}
      '';

      uiScreenshotsWith = pkgs: renameScope: pkgs.runCommand
        ("cairn-ui-screenshots" + pkgs.lib.optionalString renameScope "-provenance-control")
        {
          nativeBuildInputs = [ pkgs.chromium pkgs.python312 ];
          # 🔴 A PINNED FONT SET, AND A FONTS.CONF WRITTEN HERE RATHER THAN `makeFontsConf`'s. That one
          # also lists `/etc/fonts/conf.d`, `/usr/share/fonts` and `~/.nix-profile` — absent in the
          # sandbox, PRESENT on a host building without one — and carries no family aliases, so the
          # sans stack fell through to fontconfig's first face, DejaVu Math TeX Gyre: a serif with no
          # bold (measured: the whole surface rendered serif, and every heading lost its weight). This
          # one names ONE directory, maps both spellings of each generic (fontconfig 2.18 canonicalises
          # `sans-serif` to `sans` before matching — measured with `fc-match`, an alias on `sans-serif`
          # alone never fired) and chromium's Linux defaults, and — the rule that actually moved the
          # pixels, measured by capturing with and without it — APPENDS DejaVu Sans as the strong
          # last-resort family of every pattern, so a stack nothing above matched lands on a sans.
          FONTCONFIG_FILE = pkgs.writeText "cairn-screenshot-fonts.conf" ''
            <?xml version="1.0"?>
            <!DOCTYPE fontconfig SYSTEM "urn:fontconfig:fonts.dtd">
            <fontconfig>
              <dir>${pkgs.dejavu_fonts}/share/fonts</dir>
              <cachedir>/tmp/cairn-screenshot-fontconfig</cachedir>
              ${pkgs.lib.concatMapStrings (pair: ''
                <alias binding="same"><family>${builtins.elemAt pair 0}</family><prefer><family>${builtins.elemAt pair 1}</family></prefer></alias>
              '') [
                [ "sans" "DejaVu Sans" ] [ "sans-serif" "DejaVu Sans" ] [ "system-ui" "DejaVu Sans" ]
                [ "Arial" "DejaVu Sans" ]
                [ "serif" "DejaVu Serif" ] [ "Times New Roman" "DejaVu Serif" ]
                [ "mono" "DejaVu Sans Mono" ] [ "monospace" "DejaVu Sans Mono" ]
              ]}
              <match target="pattern"><edit name="family" mode="append_last" binding="strong"><string>DejaVu Sans</string></edit></match>
            </fontconfig>
          '';
        } ''
        export HOME="$TMPDIR/home" PYTHONDONTWRITEBYTECODE=1
        mkdir -p "$HOME" "$out"
        ${mkUiaudit pkgs}/bin/uiaudit \
          -repo-root ${uiScreenshotFixture pkgs renameScope} \
          -cairn-ui ${mkGoUI pkgs}/bin/cairn-ui \
          -work "$TMPDIR/work" \
          -port 18799 \
          -screenshots "$out"
      '';
      uiScreenshots = pkgs: uiScreenshotsWith pkgs false;

      # buildUIScreenshots writes the captured screenshots into the WORKING TREE — `buildUIIcons`' shape.
      buildUIScreenshots = pkgs: pkgs.writeShellApplication {
        name = "build-ui-screenshots";
        text = ''
          root="''${1:-$PWD}"
          dir="$root/internal/ui/screenshots"
          if [ ! -f "$dir/screenshots.json" ]; then
            echo "no $dir/screenshots.json — run this from the repository root, or pass the root as \$1" >&2
            exit 1
          fi
          rm -f "$dir"/*.png
          n=0
          for f in ${uiScreenshots pkgs}/*.png; do
            install -m 0644 "$f" "$dir/"
            n=$((n + 1))
          done
          echo "wrote $n screenshot(s) into $dir"
        '';
      };

      # buildUIStylesheet is the command a person runs after editing `tailwind.css`. It
      # writes into the WORKING TREE, which is why it is an app rather than a package:
      # the output has to be committed, and a store path cannot be.
      buildUIStylesheet = pkgs: pkgs.writeShellApplication {
        name = "build-ui-stylesheet";
        runtimeInputs = [ pkgs.tailwindcss_4 ];
        text = ''
          root="''${1:-$PWD}"
          in="$root/internal/ui/tailwind.css"
          out="$root/internal/ui/app.css"
          if [ ! -f "$in" ]; then
            echo "no $in — run this from the repository root, or pass the root as \$1" >&2
            exit 1
          fi
          tailwindcss -i "$in" -o "$out"
          echo "wrote $out"
        '';
      };

      # 🔴 THE GO POD'S IMAGE. IT IS AN ADDITION, AND UNTIL IT LANDED THERE WAS NO
      # GO SERVER IMAGE AT ALL — `packages.cairn-server-go` is a bare binary package.
      # ⚠ IT IS PUBLISHED: `.github/workflows/publish-image.yml` pushes this output
      # to the `cairn-store-go` ghcr package under a `sha-<40-hex>` tag. (The retired
      # Python pod was published beside it as `cairn-store`; that leg was deleted with it.)
      # 🔴 AND IT IS NOW DEPLOYED: the
      # cluster pulls `cairn-store-go`. ⚠ This read "PUBLISHED IS NOT DEPLOYED — no
      # manifest references it, and the cutover is a separate decision"; the cutover
      # was taken and both halves went false. It is the site an earlier draft of the
      # sweep MISSED while editing this very file — and then cited, from
      # `publish-image.yml`, as proof `flake.nix` had never made the claim.
      #
      # 🔴 IT STATES NOTHING OF THE CONTRACT ITSELF. Uid, port, exposed port and every
      # environment variable come from `serverUid`/`serverPort`/`serverEnv` above;
      # `tests/test_flake_go_image_runtime_contract.py` closes the loop, because being
      # DERIVED is a property of today's source and a copy is one edit away. (It was once
      # a THIRD build of the pod beside the Python image and `server/Dockerfile`, which is
      # why that test exists; both are retired.)
      #
      # 🔴 IT CARRIES BUSYBOX AND DECLARES `PATH` — see the 🔴 above `serverPath`. The operational procedures are the pod's,
      # not the interpreter's: `server/seed.sh` pushes the store through
      # `kubectl exec … -- tar -xf -` and runs its containment guard through `sh -c`,
      # and `server/README.md`'s credential revocation is
      # `kubectl exec … -- sh -c 'kill -HUP 1'`. Both survive the port —
      # `cmd/cairn-server/main.go` installs a `SIGHUP` handler and logs a reload
      # verdict — so an image without a shell would take away a revocation path that
      # the binary itself still implements.
      #
      # ⚠ `Cmd` NAMES THE BINARY BY ABSOLUTE STORE PATH. `/bin/cairn-server` would also resolve, and that is the reason not
      # to use it: the entrypoint would then depend on `contents` placing the package's
      # `bin/` at the image root AND on `PATH`, so a change to either would turn a
      # wiring mistake into a container that does not start.
      #
      # ⚠ `WorkingDir = "/"`: a single binary has no source tree to sit in, and every
      # path the server touches — the store, the token file — is absolute.
      mkGoServerImage = pkgs:
        let goServer = mkGoServer pkgs;
        in
        pkgs.dockerTools.buildLayeredImage {
          name = "cairn-store-go";
          tag = version;
          contents = [ goServer ] ++ goServerTools pkgs;

          # `/data` is where the PVC mounts; created and owned here so the image is
          # runnable without a mount. No `/home/nonroot`: this pod has no `HOME` — see
          # `serverEnv`.
          #
          # ⚠ THE `chown` IS UNGUARDED, AND THE RETRACTED CLAIM WAS THAT A SMOKE TEST
          # WOULD CATCH IT. The sentence that used to carry this — "nothing runs this
          # image" — is NO LONGER TRUE: `.github/workflows/publish-image.yml` runs it
          # three ways before it publishes. The claim NARROWS rather than lapses,
          # because none of the three reads OWNERSHIP: `ls -A /data | wc -l` counts
          # NAMES and a root-owned `/data` is still listable by this uid;
          # `cairn-server -routes` never touches `/data`; and the no-token start
          # refuses at `authz.LoadTokens` (78) BEFORE `api.New` reads the store root,
          # so nothing writes. A `chown` mutant therefore still survives — now with
          # three smoke runs that structurally cannot notice. `ci.yml` remains a build
          # assertion only, and says so in its own comment. (The `mkdir` is not a
          # survivor — dropping it while keeping the `chown` fails the build.) Whether
          # a PVC mounting over `/data` would mask it is a fact about a manifest
          # outside this repo and is not verifiable here.
          #
          # ⚠ SCOPE OF THAT NARROWING: it was derived by READING the three commands in
          # the publish workflow's Go control step against `cmd/cairn-server/main.go`'s
          # startup order, not by building a `chown`-less image and watching the step
          # stay green. If you close it, close it with a control that reads ownership.
          fakeRootCommands = ''
            mkdir -p ./data
            chown -R ${toString serverUid}:${toString serverUid} ./data
          '';
          enableFakechroot = true;

          config = {
            Cmd = [ "${pkgs.lib.getExe goServer}" ];
            Env = pkgs.lib.mapAttrsToList (k: v: "${k}=${v}") (serverEnv // {
              PATH = serverPath;
              SSL_CERT_FILE = goServerCaBundle pkgs;
            });
            User = "${toString serverUid}:${toString serverUid}";
            ExposedPorts = { "${toString serverPort}/tcp" = { }; };
            WorkingDir = "/";
          };
        };

      # A FOURTH IMAGE, AND THE FIRST THAT IS NOT A POD: `cmd/cairn-ui` is the browser
      # surface. It reuses `mkGoServerImage`'s shape wherever the shape is genuinely the
      # same thing — the nonroot uid, the busybox toolchain, the named CA bundle, an
      # absolute-store-path `Cmd`, `WorkingDir = "/"` — and diverges in exactly two
      # places, both of which are properties of what this program IS rather than
      # preferences:
      #
      # 🔴 (1) IT HAS A SECOND WRITABLE PATH, AND THAT IS THE WHOLE DIFFERENCE. The pod
      # writes nothing: its `/data` is a read path and its token file is a mounted
      # secret. This surface OWNS A SESSION TABLE — `identity.FileSessionStore` rewrites
      # it under an exclusive `flock` on every sign-in, sign-out and expiry sweep — so
      # `uiSessionDir` is created AND chowned here. ⚠ The `chown` is what the pod's
      # equivalent comment calls an unguarded mutant; here it is NOT, because
      # `OpenFileSessionStore` refuses at startup (exit 78) when the directory is not
      # writable by this uid, which is a control that reads the effect of ownership
      # rather than the ownership bit. A `chown`-less image therefore fails to start
      # instead of serving — the loud direction.
      #
      # 🔴 (2) IT DECLARES NO STORE OR JOURNAL PATH, DELIBERATELY. Both are compiled-in
      # defaults the program already falls back to (`/data`, and a control journal that
      # REFUSES rather than defaults), and `mkGoServerImage`'s env history is the reason
      # not to restate them: three `SUBSYSTEM_STORE_*` variables were set to values
      # byte-identical to the code defaults, so they configured nothing while emitting a
      # deprecation warning at every pod start that no manifest could clear. The env here
      # is `PATH` and the CA bundle and nothing else; everything operational arrives as a
      # flag or an env var from the Deployment.
      #
      # ⚠ THE CA BUNDLE IS CARRIED WITHOUT A CONSUMER OF ANY KIND, AND THE HONEST VERSION
      # IS BLUNTER THAN "UNTESTED". This binary has NO WIRED TLS-EGRESS PATH AT ALL:
      # `internal/ui/auth.go` passes `nil` in the Supabase slot of `identity.Backends`, and
      # there is no `http.Client` or `http.Get` anywhere under `cmd/cairn-ui` or
      # `internal/ui` — measured. So this is not a fetch that has never been exercised
      # against a real issuer; it is a fetch that cannot currently happen. It is here because the surface
      # this image exists to publish is the one that will do it, and because the pod's
      # own bundle was measured INERT IN BOTH DIRECTIONS (121 roots with the variable set,
      # unset, and pointed at `/nonexistent`) — so its presence is cheap and its absence
      # would be discovered by a handshake failure in production. Do not read it as
      # evidence that TLS egress works here.
      mkGoUIImage = pkgs:
        let goUI = mkGoUI pkgs;
        in
        pkgs.dockerTools.buildLayeredImage {
          name = "cairn-ui";
          tag = version;
          contents = [ goUI ] ++ goServerTools pkgs;

          fakeRootCommands = ''
            mkdir -p .${uiSessionDir}
            chown -R ${toString serverUid}:${toString serverUid} .${uiSessionDir}
          '';
          enableFakechroot = true;

          config = {
            Cmd = [ "${pkgs.lib.getExe goUI}" ];
            Env = pkgs.lib.mapAttrsToList (k: v: "${k}=${v}") {
              PATH = serverPath;
              SSL_CERT_FILE = goServerCaBundle pkgs;
            };
            User = "${toString serverUid}:${toString serverUid}";
            ExposedPorts = { "${toString uiPort}/tcp" = { }; };
            WorkingDir = "/";
          };
        };
    in
    {
      packages = forAll (pkgs:
        {
          # 🔴 `default` IS THE GO CLIENT — the only client. The cutover was an OPERATOR
          # DECISION, never a gate outcome; the Python client (`packages.cairn`, `apps.cairn`)
          # was retired afterwards and there is no `#cairn` attribute any more.
          #
          # 🔴 THIS LINE AND `apps.default` MOVE TOGETHER OR NOT AT ALL — see the block
          # above `apps` for why one alone gives two clients under one name.
          default = mkGoClient pkgs;
          cairn-server-go = mkGoServer pkgs;
          cairn-go = mkGoClient pkgs;
          # 🔴 THE BROWSER SURFACE HAS NO `apps` ENTRY AND IS NOT IN `default`: it is
          # built by name or not at all. ⚠ THAT IS A FACT ABOUT THIS FLAKE AND NOT ABOUT
          # WHAT IS RUNNING, WHICH IS THE INFERENCE TWO EARLIER WORDINGS MADE HERE. The
          # first said "AND NOTHING ELSE — no `apps` entry, no image"; the second said
          # this is "what 'deployed by nothing' means concretely". There IS an image
          # (`packages.ui-image`), `publish-image.yml` PUSHES it, and a manifest in the
          # operator's GitOps repository DEPLOYS it. A missing `apps` entry never
          # implied any of that.
          cairn-ui = mkGoUI pkgs;
          cairn-capture = mkGoCapture pkgs;
          cairn-summary = mkSummaryPlugin pkgs;
          cairn-clickup = mkClickupPlugin pkgs;
        }
        // nixpkgs.lib.optionalAttrs (builtins.elem pkgs.stdenv.hostPlatform.system linuxSystems) {
          # ⚠ `server-image-go` KEEPS ITS SUFFIX although the Python `server-image` it was
          # distinguished from is retired: `publish-image.yml` builds it by name and
          # consumers pin the `cairn-store-go` package it publishes to. Renaming either is a
          # deploy decision, not a cleanup.
          server-image-go = mkGoServerImage pkgs;

          # 🔴 `ui-image`, NOT `ui-image-go`. This surface never had a second
          # implementation, so a suffix would imply a counterpart a reader would then go
          # looking for.
          #
          # ⚠ IT IS PUBLISHED, AND THE CLAIM THAT IT WAS NOT IS RETRACTED — the wording
          # here has now been wrong in BOTH directions, which is why the record is kept.
          # It first read "It publishes to its own ghcr package", present tense, for a leg
          # the same change deliberately excluded. It was then corrected to "NOTHING
          # PUBLISHES IT YET", which is the sentence that went stale: that workflow now builds this derivation, pushes it under the OCI name
          # below, and PROVES the result pullable with no credentials. So the name below
          # is a package anybody can pull.
          ui-image = mkGoUIImage pkgs;
        });

      # 🔴 `apps.default` MOVES WITH `packages.default` OR NOT AT ALL — AND TODAY THAT
      # MEANS BOTH HAVE MOVED, TO THE GO CLIENT. `nix run github:…/cairn` resolves
      # `apps.default` FIRST and only falls back to `packages.default`'s `mainProgram`,
      # so flipping one alone would leave `nix run` on one client while
      # `nix profile install` and every flake input got the other — one name, two
      # clients, differing by which command the consumer happened to use.
      #
      # ⚠ THERE IS NO `apps.cairn` ANY MORE. It was the opt-out to the retired Python
      # client, kept while that client shipped; it went with `packages.cairn`.
      #
      # ⚠ THERE IS NO `apps.cairn-go`, DELIBERATELY. `nix run .#cairn-go` already
      # resolves through `packages.cairn-go`'s `mainProgram = "cairn"` — measured, not
      # assumed — so an entry here would be a second name for one binary with nothing to
      # buy.
      apps = forAll (pkgs: {
        default = {
          type = "app";
          program = "${nixpkgs.lib.getExe (mkGoClient pkgs)}";
        };
        # ⚠ A DEVELOPER COMMAND, NOT A CLIENT, AND IT IS THE ONE APP HERE THAT WRITES TO
        # THE WORKING TREE. `nix run .#build-ui-stylesheet` regenerates
        # `internal/ui/app.css` from `internal/ui/tailwind.css`. It is not part of the
        # default wiring the check below pins, and adding it changes nothing there.
        build-ui-stylesheet = {
          type = "app";
          program = "${nixpkgs.lib.getExe (buildUIStylesheet pkgs)}";
        };
        # The icons' equivalent: `nix run .#build-ui-icons` re-renders `internal/ui/icons/*.png`
        # from the templates and `variants.json`. A developer command for the reason above.
        build-ui-icons = {
          type = "app";
          program = "${nixpkgs.lib.getExe (buildUIIcons pkgs)}";
        };
        # And the install screenshots': `nix run .#build-ui-screenshots` re-captures
        # `internal/ui/screenshots/*.png` from the synthetic world, in the sandbox.
        build-ui-screenshots = {
          type = "app";
          program = "${nixpkgs.lib.getExe (buildUIScreenshots pkgs)}";
        };
      });

      checks = forAll (pkgs: {
        # Each module's suite, once; every Go package below depends on its module's entry.
        go-module-tests = mkGoModuleTests pkgs;
        plugins-module-tests = mkPluginModuleTests pkgs;
        cairn-server-go = mkGoServer pkgs;
        cairn-go = mkGoClient pkgs;
        cairn-ui = mkGoUI pkgs;
        cairn-capture = mkGoCapture pkgs;
        cairn-summary = mkSummaryPlugin pkgs;
        cairn-clickup = mkClickupPlugin pkgs;

        # 🔴 THE CHECKED-IN STYLESHEET IS WHAT THE BINARY SERVES, SO A STALE ONE SHIPS
        # SILENTLY. `internal/ui/app.css` is `//go:embed`ed, so nothing about editing
        # `tailwind.css` and forgetting to regenerate is loud: the build succeeds, every
        # test passes, and the surface serves the previous theme. This check regenerates
        # from the source inside the sandbox and refuses a difference.
        #
        # ⚠ IT PINS A RELATIONSHIP, WHICH IS WHY NEITHER SIDE ON ITS OWN WOULD DO. "The
        # CSS compiles" passes for a tree whose committed output is a month old; "the
        # committed file is non-empty" passes for one that was hand-written. The
        # comparison is the claim.
        #
        # 🔴 AND IT VALIDATES ITS OWN INSTRUMENT BEFORE READING ITS VERDICT. `diff`
        # returning 0 is indistinguishable from `diff` never running — a mistyped path, a
        # tool that is not on `PATH`, a comparison against a file that does not exist. So
        # a NEGATIVE CONTROL runs first: the same `diff`, over the same generated bytes
        # with one line appended, which MUST report a difference. If the control passes
        # quietly the check exits non-zero saying it could not vouch, rather than
        # reporting a green it has no basis for.
        ui-stylesheet-is-current =
          pkgs.runCommand "cairn-ui-stylesheet-is-current"
            { nativeBuildInputs = [ pkgs.diffutils ]; } ''
            generated=${uiStylesheet pkgs}
            committed=${./internal/ui/app.css}

            # Negative control FIRST. A `diff` that cannot go red makes the comparison
            # below a fact about the instrument and not about the tree.
            cp "$generated" ./control.css
            # A store path is read-only and `cp` carries the mode with it.
            chmod u+w ./control.css
            echo "/* a line no generator emits */" >> ./control.css
            if diff -q "$generated" ./control.css > /dev/null 2>&1; then
              echo "FAIL (could not vouch): the negative control COMPARED EQUAL. diff is"
              echo "not distinguishing files here, so the comparison below would report a"
              echo "green it has no basis for."
              exit 2
            fi

            if ! diff -u "$committed" "$generated"; then
              echo ""
              echo "FAIL: internal/ui/app.css is not what internal/ui/tailwind.css generates."
              echo "app.css is BUILD OUTPUT and must never be hand-edited. Regenerate it:"
              echo ""
              echo "    nix run .#build-ui-stylesheet"
              echo ""
              echo "…then commit the result in the same change as the tailwind.css edit."
              exit 1
            fi
            touch $out
          '';

        # 🔴 THE COMMITTED ICONS ARE WHAT `uiIcons` RENDERS, BYTE FOR BYTE — `ui-stylesheet-is-current`'s
        # relationship, over a SET of files. Three claims, each of which the others cannot make:
        # the committed set and the rendered set are the SAME NAMES (a PNG for a variant nobody
        # listed, or a listed variant never rendered, fails here); every pair is byte-equal; and
        # the number compared is the number `variants.json` implies, so an empty directory cannot
        # compare equal to an empty render.
        #
        # 🔴 NEGATIVE CONTROL FIRST, `cmp` over a rendered icon with ONE BYTE APPENDED, which must
        # compare unequal — or the check exits 2 ("could not vouch"), never 0.
        ui-icons-are-current =
          pkgs.runCommand "cairn-ui-icons-are-current"
            { nativeBuildInputs = [ pkgs.diffutils pkgs.coreutils ]; } ''
            generated=${uiIcons pkgs}
            committed=${./internal/ui/icons}
            expected=${toString (builtins.length uiIconFiles)}

            first=$(ls "$generated" | head -n 1)
            cp "$generated/$first" ./control.png
            chmod u+w ./control.png
            printf 'x' >> ./control.png
            if cmp -s "$generated/$first" ./control.png; then
              echo "FAIL (could not vouch): the negative control COMPARED EQUAL, so cmp is not"
              echo "distinguishing files here and the comparison below would be a green about nothing."
              exit 2
            fi

            gen=$(cd "$generated" && ls -1 -- *.png | sort)
            com=$(cd "$committed" && ls -1 -- *.png | sort)
            if [ "$gen" != "$com" ]; then
              echo "FAIL: the committed icon SET is not the rendered set."
              diff <(echo "$com") <(echo "$gen") || true
              echo "Regenerate with: nix run .#build-ui-icons"
              exit 1
            fi
            compared=0
            stale=""
            for f in $gen; do
              if ! cmp -s "$committed/$f" "$generated/$f"; then
                stale="$stale $f"
              fi
              compared=$((compared + 1))
            done
            if [ "$compared" != "$expected" ]; then
              echo "FAIL (could not vouch): compared $compared icon(s), variants.json implies $expected."
              exit 2
            fi
            if [ -n "$stale" ]; then
              echo "FAIL: these committed icons are not what the templates render:$stale"
              echo "They are BUILD OUTPUT and must never be hand-edited. Regenerate them:"
              echo ""
              echo "    nix run .#build-ui-icons"
              exit 1
            fi
            echo "ui-icons-are-current: $compared icon(s) byte-equal to the render; negative control caught"
            touch $out
          '';

        # 🔴 THE COMMITTED INSTALL SCREENSHOTS ARE WHAT `uiScreenshots` CAPTURES, BYTE FOR BYTE —
        # `ui-icons-are-current`'s three claims over `screenshots.json`'s set (same NAMES, every pair
        # byte-equal, the count the json implies), plus a fourth the icons do not need:
        #
        # 🔴 THE PROVENANCE CONTROL. The render is re-captured from a fixture with ONE scope renamed and
        # must DIFFER from the committed set in at least one file — otherwise the comparison below would
        # equally pass for a picture that does not depend on the fixture at all (a blank page, an error
        # page, a constant), and "equal to the derivation" would say nothing about where the pixels came
        # from. Exit 2 ("could not vouch") if it does not.
        #
        # 🔴 NEGATIVE CONTROL FIRST, `cmp` over a captured screenshot with ONE BYTE APPENDED, which must
        # compare unequal — or exit 2, never 0.
        ui-screenshots-are-current =
          pkgs.runCommand "cairn-ui-screenshots-are-current"
            { nativeBuildInputs = [ pkgs.diffutils pkgs.coreutils ]; } ''
            generated=${uiScreenshots pkgs}
            renamed=${uiScreenshotsWith pkgs true}
            committed=${./internal/ui/screenshots}
            expected=${toString (builtins.length uiScreenshotFiles)}

            first=$(ls "$generated" | head -n 1)
            cp "$generated/$first" ./control.png
            chmod u+w ./control.png
            printf 'x' >> ./control.png
            if cmp -s "$generated/$first" ./control.png; then
              echo "FAIL (could not vouch): the negative control COMPARED EQUAL, so cmp is not"
              echo "distinguishing files here and the comparison below would be a green about nothing."
              exit 2
            fi

            moved=0
            for f in $(cd "$generated" && ls -1 -- *.png); do
              if ! cmp -s "$generated/$f" "$renamed/$f"; then
                moved=$((moved + 1))
              fi
            done
            if [ "$moved" = 0 ]; then
              echo "FAIL (could not vouch): the PROVENANCE control renamed a fixture scope and NO screenshot"
              echo "changed, so the pictures do not depend on the synthetic world and 'equal to the"
              echo "derivation' would say nothing about where their pixels came from."
              exit 2
            fi

            gen=$(cd "$generated" && ls -1 -- *.png | sort)
            com=$(cd "$committed" && ls -1 -- *.png | sort)
            if [ "$gen" != "$com" ]; then
              echo "FAIL: the committed screenshot SET is not the captured set."
              diff <(echo "$com") <(echo "$gen") || true
              echo "Regenerate with: nix run .#build-ui-screenshots"
              exit 1
            fi
            compared=0
            stale=""
            for f in $gen; do
              if ! cmp -s "$committed/$f" "$generated/$f"; then
                stale="$stale $f"
              fi
              compared=$((compared + 1))
            done
            if [ "$compared" != "$expected" ]; then
              echo "FAIL (could not vouch): compared $compared screenshot(s), screenshots.json implies $expected."
              exit 2
            fi
            if [ -n "$stale" ]; then
              echo "FAIL: these committed screenshots are not what the synthetic world renders:$stale"
              echo "They are BUILD OUTPUT and must never be hand-edited. Regenerate them:"
              echo ""
              echo "    nix run .#build-ui-screenshots"
              exit 1
            fi
            echo "ui-screenshots-are-current: $compared screenshot(s) byte-equal to the capture; negative control"
            echo "caught; provenance control moved $moved screenshot(s)"
            touch $out
          '';

        # 🔴 WHICH CLIENT THE UNQUALIFIED NAMES RESOLVE TO, PINNED AS A RELATIONSHIP
        # BETWEEN RESOLVED DERIVATIONS. Before this check, NOTHING in the repository
        # asserted it: `packages.default`/`apps.default` appeared in `flake.nix` and in no
        # test, and every CI job builds by explicit attribute. The wiring was pinned by
        # PROSE, and prose is walkable:
        #
        #   • a flip taken on the wrong licence, REVERTED once already, could land fully
        #     green — nothing here would have noticed either the flip or the revert;
        #   • a HALF-FLIP — `packages.default` moved, `apps.default` not, or the reverse —
        #     is also fully green, and it is the dangerous half: `nix run github:…/cairn`
        #     resolves `apps.default` FIRST and only falls back to `packages.default`'s
        #     `mainProgram`, so the run path and the build path would serve two different
        #     clients under ONE name, differing by which command the consumer used;
        #   • a later accidental revert of either line would be invisible.
        # (While the Python client shipped this also pinned `apps.cairn`/`packages.cairn` as
        # the documented opt-out; both were retired with it.)
        #
        # 🔴 IT COMPARES RESOLVED DERIVATIONS, NOT SPELLINGS. A guard matching the string
        # `mkGoClient` in this file is walkable by renaming the binding while the wiring
        # stays wrong, and is red on a rename that changed nothing. `apps.default` is an
        # APP rather than a package, so its `program` is resolved to the executable it
        # actually points at and compared against the DEFAULT PACKAGE's `mainProgram`
        # executable — two things of the same kind.
        #
        # ⚠ IT IS DELIBERATELY BUILD-FREE: the paths are taken at EVALUATION time with the
        # string context discarded, so this derivation depends on no client and cannot be
        # red for a reason that is not a wiring difference. A kill for the wrong reason —
        # the Go compiler failing, say — would read here as "the default moved", which is
        # the one thing this check must never say by accident.
        #
        # 🔴 AND THE TWO `getExe`-DERIVED OPERANDS OF THE `apps.default` EQUALITY ARE THE
        # SAME EXPRESSION, SO THEY MOVE TOGETHER — a COMMON-MODE blind spot rather than a
        # comparison. Measured: `lib.getExe` on a derivation whose `meta.mainProgram` has
        # been removed does not error — it emits a DEPRECATION WARNING and falls back to
        # the pname, returning `…/bin/cairn-go`. Both sides of that equality then hold the
        # same wrong path and compare equal while `nix run github:ZacxDev/cairn` fails on
        # a missing binary. Nothing else covers it: `go-client-declares-its-verbs` puts
        # the package on `PATH` and calls `cairn`, which proves `bin/cairn` EXISTS and
        # says nothing about `mainProgram`, and no CI job runs `.#` bare. The NAME check
        # below is the second, independent reading.
        #
        # ⚠ WHAT IT DOES NOT CLAIM: anything about the client's BEHAVIOUR. The name check
        # exists for `mkGoClient`, whose pname (`cairn-go`) and mainProgram (`cairn`) DIFFER.
        default-is-the-go-client =
          let
            system = pkgs.stdenv.hostPlatform.system;
            # `builtins.unsafeDiscardStringContext` is what makes this a wiring assertion
            # rather than a build: the store path is known without realising anything.
            path = drv: builtins.unsafeDiscardStringContext drv.outPath;
            exe = drv: builtins.unsafeDiscardStringContext (nixpkgs.lib.getExe drv);
            defaultPkg = path self.packages.${system}.default;
            goPkg = path self.packages.${system}.cairn-go;
            defaultExe = exe self.packages.${system}.default;
            appProgram =
              builtins.unsafeDiscardStringContext self.apps.${system}.default.program;
            # The client declares `mainProgram = "cairn"`, which is the single name every
            # documented invocation uses. `mkGoClient`'s pname is `cairn-go`, so this is
            # the one operand where the fallback is DISTINGUISHABLE from the intent.
            wantExeName = "cairn";
          in
          pkgs.runCommand "cairn-default-is-the-go-client" { } ''
            failed=0

            # ⚠ AN INVARIANT GUARD, AND LABELLED AS ONE BECAUSE THE HAZARD ITS FIRST
            # COMMENT NAMED IS UNREACHABLE. That comment read as regression coverage of a
            # missing flake attribute resolving to `""`. Measured: a missing attribute is
            # an EVAL ERROR (`error: attribute 'nosuchattr' missing`), so this derivation
            # is never built and no run of it can observe that case. What it DOES pin is
            # the floor every equality below rests on — two empty strings compare equal,
            # so the comparisons are only as good as their operands being store paths.
            # Keep it, and do not count it as coverage of a defect anyone has observed.
            for p in '${defaultPkg}' '${goPkg}' '${defaultExe}' '${appProgram}'; do
              case "$p" in
                /nix/store/?*) ;;
                *)
                  echo "FAIL: '$p' is not a store path — an attribute resolved to nothing,"
                  echo "      and every comparison below would then be an equality between"
                  echo "      two empty strings."
                  failed=1
                  ;;
              esac
            done

            if [ "${defaultPkg}" != "${goPkg}" ]; then
              echo "FAIL: packages.default is NOT packages.cairn-go."
              echo "      packages.default  = ${defaultPkg}"
              echo "      packages.cairn-go = ${goPkg}"
              echo "      The default client is whatever a consumer gets from"
              echo "      \`nix profile install github:…/cairn\` and from a flake input that"
              echo "      names no attribute. Moving it is a cutover decision, not a build."
              failed=1
            fi

            if [ "${appProgram}" != "${defaultExe}" ]; then
              echo "FAIL: apps.default and packages.default resolve to DIFFERENT executables."
              echo "      apps.default.program        = ${appProgram}"
              echo "      getExe packages.default     = ${defaultExe}"
              echo "      \`nix run github:…/cairn\` resolves apps.default FIRST and only falls"
              echo "      back to packages.default's mainProgram, so this state gives ONE name"
              echo "      two clients — which one you get depends on the command you ran."
              failed=1
            fi

            # 🔴 THE NAME, NOT ANOTHER EQUALITY — the common-mode reading. See the block
            # above: a removed `meta.mainProgram` moves BOTH sides of an equality at once,
            # so the equalities cannot see it. `getExe` falls back to the pname with only a
            # deprecation warning, which turns the Go client's executable into `cairn-go`
            # and breaks every documented invocation while the comparisons stay green.
            for spec in \
              'getExe packages.default|${builtins.baseNameOf defaultExe}' \
              'apps.default.program|${builtins.baseNameOf appProgram}'; do
              label="''${spec%%|*}"
              name="''${spec##*|}"
              if [ "$name" != '${wantExeName}' ]; then
                echo "FAIL: $label resolves to an executable named '$name', not"
                echo "      '${wantExeName}'. meta.mainProgram is missing or wrong, and getExe"
                echo "      fell back to the pname with a deprecation warning rather than an"
                echo "      error. Every equality in this check still passes — both operands"
                echo "      move together — while \`nix run\` serves a binary under a name"
                echo "      nothing documented here uses."
                failed=1
              fi
            done

            [ "$failed" -eq 0 ] || exit 1

            echo "ok: packages.default == packages.cairn-go == ${defaultPkg}"
            echo "    apps.default.program == ${appProgram}"
            echo "    both resolved programs are named '${wantExeName}'"
            {
              echo "packages.default ${defaultPkg}"
              echo "packages.cairn-go ${goPkg}"
              echo "apps.default.program ${appProgram}"
              echo "exe-name ${wantExeName}"
            } > $out
          '';

        # 🔴 THE CAPTURE AGENT'S REDACTION SELF-TEST, RUN BY THE BUILT BINARY — closing-condition part 3.
        # This is the stripped binary a host installs, under the pinned toolchain; CI's `nix` job
        # builds it by name. The self-test plants its secrets at RUN time and needs no host key, no
        # store and no network, which is why the sandbox can run it at all; it says nothing about a
        # real host's transcripts. It reads the CONTENT, not the exit code alone: the last line must
        # be the SUMMARY pair with caught equal to planted and clean-damaged 0. (A `-verbs` mode
        # ledger stood beside it in S2's first build and was removed on review, D2: no Python side
        # owns that contract, so printing it and diffing a third hand list measured nothing new.)
        cairn-capture-self-test = pkgs.runCommand "cairn-capture-self-test"
          { nativeBuildInputs = [ (mkGoCapture pkgs) ]; } ''
          rc=0
          cairn-capture --self-test > selftest.txt || rc=$?
          cat selftest.txt
          if [ "$rc" -ne 0 ]; then
            echo "FAIL: cairn-capture --self-test exited $rc (2 = the instrument could not vouch)."
            exit 1
          fi
          if ! tail -n 1 selftest.txt | grep -Eq '^SUMMARY redaction: planted=([0-9]+) caught=\1 clean-damaged=0$'; then
            echo "FAIL: the self-test's last line is not the SUMMARY pair with caught=planted and clean-damaged=0."
            exit 1
          fi
          touch $out
        '';

        # 🔴 THE GO CLIENT'S OWN LEDGER, READ OUT OF THE RUNNING BINARY — the one claim a
        # compile cannot make: a client that GAINED a verb or silently LOST one, or whose exit
        # codes moved, is a red check here rather than a surprise for a caller.
        #
        # 🔴 AND IT IS A PAIR, NOT A ZERO. A check that asserted only "the command exited 0"
        # would pass for a binary that printed nothing. The exact set is pinned by hand here
        # — and `tests/test_capability_ledger.py` pins that hand list against the capability
        # ledger, so it is not free text. 🔴 THE SET IS THE
        # HEREDOC BELOW AND THE COUNT IS NOT WRITTEN DOWN ANYWHERE IN THIS COMMENT: a number
        # here would be a hand list one word long, which is the thing the heredoc replaced.
        #
        # ⚠ WHAT THIS SANDBOX CANNOT HAVE: no store, no token, no network and no HOME with a
        # cache root, so it exercises the LEDGERS and nothing about reading or writing. The Go
        # client's own tests (against an in-process pod) and the end-to-end scripts under
        # `tests/` are what measure behaviour.
        go-client-declares-its-verbs = pkgs.runCommand "cairn-go-client-declares-its-verbs"
          { nativeBuildInputs = [ (mkGoClient pkgs) ]; } ''
          set -o pipefail
          cairn -verbs > verbs.txt
          cairn -exit-codes > codes.txt

          if ! grep -q . verbs.txt || ! grep -q . codes.txt; then
            echo "FAIL: the binary printed NO verb or NO exit code, so a ledger built from"
            echo "      this output would agree with anything."
            exit 1
          fi

          # 🔴 ONE LIST, SORTED, AND NOT FREE TEXT: `tests/test_capability_ledger.py` pins it
          # against `testlib/capability_ledger.LEDGER`'s verbs, so a verb cannot be added
          # here alone without a red test. (Until the Python client was retired this was two
          # lists — the verbs both clients had, and the Go-only ones; the split was FOLDED,
          # not dropped, when there stopped being a second client to differ from.)
          cat > want-all-verbs.txt <<'EOF'
          append writes
          arc-memberships reads
          arc-register writes
          arc-show reads
          arcs reads
          associate reads
          audit-refs reads
          create writes
          doctor reads
          fold reads
          hostid reads
          log reads
          ls-entries reads
          memo-check reads
          memo-read reads
          memo-retract writes
          memo-send writes
          parse reads
          put writes
          recall reads
          refs reads
          routes reads
          search reads
          sessions reads
          sources reads
          sync reads
          transcript reads
          validate reads
          EOF
          sed -i 's/^ *//; /^$/d' want-all-verbs.txt

          if ! diff -u want-all-verbs.txt verbs.txt; then
            echo "FAIL: the Go client's declared verb set is not the set this check names."
            echo "      A verb is a CAPABILITY — the ledger in tests/testlib/capability_ledger.py"
            echo "      has a row per capability and asserts it against the HTTP route table."
            echo "      Adding or removing one here means updating that ledger in the same change."
            # 🔴 SINGLE-QUOTED, BECAUSE BACKTICKS IN A DOUBLE-QUOTED `echo` ARE A COMMAND
            # SUBSTITUTION. Measured while running this check's own negative control: the
            # failure message printed `writes: command not found` and lost the word it was
            # about — a refusal that mangles its own explanation, on the one path nobody reads
            # until something is already broken.
            echo '      The `writes` flag is not decoration either: it decides whether an'
            echo "      unreachable store exits 7 (the record was NOT made) or 3 (nothing was"
            echo "      displayed)."
            exit 1
          fi

          # 🔴 THE SHARED EXIT-CODE SET, COMPUTED FROM THE BINARY'S OWN TWO TABLES. `{0, 9}` is
          # the documented set; a client code colliding with `doctor`'s 10 would move it.
          grep '^client ' codes.txt | awk '{print $3}' | sort -u > client-values.txt
          grep '^doctor ' codes.txt | awk '{print $3}' | sort -u > doctor-values.txt
          comm -12 client-values.txt doctor-values.txt > shared.txt
          printf '0\n9\n' > want-shared.txt
          if ! diff -u want-shared.txt shared.txt; then
            echo "FAIL: the Go client's exit codes share $(wc -l < shared.txt) value(s) with"
            echo "      its doctor's, not exactly {0, 9}. GROWN means a new overlap nobody"
            echo "      documented; SHRUNK means the 9 was renumbered and the comment that"
            echo "      states the overlap is now false."
            exit 1
          fi

          echo "ok: $(wc -l < verbs.txt) declared verbs, $(wc -l < codes.txt) exit codes,"
          echo "    shared set exactly {0, 9}"
          cat verbs.txt codes.txt > $out
        '';

        # 🔴 THE POSITIVE HALF FOR THE GO SERVER, AND IT IS A DIFFERENT CLAIM
        # FROM "IT COMPILES". `mkGoModuleTests`, a build input of the package, runs
        # the unit tests; this runs the BINARY and reads what it prints, which is the one
        # thing a compile cannot establish — that the dispatch tables were
        # actually wired and agree with the ledger the conformance suite reads.
        #
        # 🔴 AND IT IS A PAIR, NOT A ZERO. A check that asserted only "the
        # command exited 0" would pass for a binary that printed nothing, which
        # is the reassuring zero this repository keeps finding. So the exact
        # route set is pinned, spelled out by hand — the same set
        # `tests/test_conformance_suite.py` spells as `EXPECTED_ROUTES`.
        #
        # ⚠ WHAT THIS SANDBOX CANNOT HAVE, stated rather than assumed away: no
        # store, no token file and no network, so it exercises the LEDGER and
        # nothing about serving. The conformance corpus is what measures the
        # served behaviour, and it needs a running server that a nix sandbox is
        # the wrong place for.
        go-server-declares-its-routes = pkgs.runCommand "cairn-go-server-declares-its-routes"
          { nativeBuildInputs = [ (mkGoServer pkgs) ]; } ''
          set -o pipefail
          cairn-server -routes > routes.txt

          if ! grep -q . routes.txt; then
            echo "FAIL: the binary printed NO route at all, so a ledger built from"
            echo "      this output would agree with anything."
            exit 1
          fi

          # One list, sorted. `tests/test_capability_ledger.py` pins it against the ledger's
          # routes (the old Go-only half was folded in when the oracle was retired).
          cat > want-all.txt <<'EOF'
          GET arc
          GET arcs
          GET memberships
          GET recall
          GET search
          GET sessions
          GET snapshot
          GET sources
          GET whoami
          HEAD arc
          HEAD arcs
          HEAD memberships
          HEAD recall
          HEAD search
          HEAD sessions
          HEAD snapshot
          HEAD sources
          HEAD whoami
          POST entry
          PUT arc
          PUT entry
          EOF
          sed -i 's/^ *//; /^$/d' want-all.txt

          if ! diff -u want-all.txt routes.txt; then
            echo "FAIL: the Go server's declared route set is not the set this check"
            echo "      names. Adding a row to a dispatch table is adding a public,"
            echo "      internet-reachable endpoint, and this is where somebody has"
            echo "      to think about it — update the conformance request list and"
            echo "      record its goldens (run_go.sh record) in the same change."
            exit 1
          fi

          echo "ok: $(wc -l < routes.txt) declared routes, matching the ledger"
          cp routes.txt $out
        '';

        # 🔴 THE UI IMAGE'S SESSION DIRECTORY, READ OUT OF THE BUILT LAYERS — AND THIS
        # IS A `checks.*` ENTRY RATHER THAN A PYTEST ASSERTION FOR ONE MEASURED REASON.
        # `tests/test_flake_ui_image_runtime_contract.py` carries the same assertion, and
        # in CI it can only ever SKIP: the `tests` job installs Python and pytest and has
        # NO nix, so that test's own `nix build` fails and it skips — and a skip nobody
        # counts is a pass. This runs in the `nix` job, where a built image exists by
        # construction.
        #
        # 🔴 IT IS THE ASSERTION THE CONFIG BLOCK CANNOT MAKE. Everything else about this
        # image — uid, port, env, entrypoint — is a metadata field whose only statement is
        # `flake.nix` itself, so reading the text proves as much as reading the artefact.
        # Ownership of a DIRECTORY is not: it is produced by `fakeRootCommands` under
        # `enableFakechroot`, and the sibling pod's comment records its own `chown` mutant
        # SURVIVING three smoke runs because none of them read ownership. This reads it.
        #
        # ⚠ OPERATIONALLY: `identity.OpenFileSessionStore` refuses to start (78) when it
        # cannot write the session table, so a root-owned directory here does not degrade
        # the surface — it produces a pod that never comes up. Loud, but only if somebody
        # notices before the deploy.
        ui-image-owns-its-session-dir =
          pkgs.runCommand "cairn-ui-image-owns-its-session-dir"
            # 🔴 `(python pkgs)`, NEVER `pkgs.python3`. The bare attribute follows nixpkgs
            # — measured 3.14.7 against this lock, where `python` is 3.12.14 and CI pins
            # 3.12 — so a check written with it would take its verdict from an interpreter
            # nothing else in this repository runs. `AGENTS.md` records that exact incident
            # ("A bare `pkgs.python3` followed nixpkgs to 3.14 and shipped an interpreter
            # NOTHING in this repo had ever run the suite under"), and this line was
            # written with it anyway, ~1100 lines below the comment recording it. An audit
            # caught it before merge.
            { nativeBuildInputs = [ (python pkgs) ]; } ''
            set -o pipefail
            python3 "${./tests/ui_image_session_dir_check.py}" \
              "${mkGoUIImage pkgs}" "${uiSessionDir}" ${toString serverUid} | tee $out
          '';

        # ⚠ THERE IS NO `go-ui-declares-its-routes` HERE, AND ITS ABSENCE IS A
        # DECISION RATHER THAN A GAP — a draft of this file carried one, modelled on
        # `go-server-declares-its-routes` above. That check earns its place because
        # the pod's route set is the SERVED CONTRACT `tests/conformance/requests.json`
        # replays, and the ledger read out of the running program is a genuinely second
        # instrument in a second environment. The UI has neither — `ui.DeclaredRoutes()` derives
        # from the same map its dispatcher reads, and the only expectation anywhere
        # is a hand-written list. A check that ran the binary to print that list and
        # diffed it against a third hand-written copy would restate one claim down a
        # longer path — and that reasoning does not change with the row COUNT, which
        # is why this comment no longer quotes one. `internal/ui`'s
        # `TestTheRouteLedgerMatchesTheDispatchTable` is the one mechanism kept, and
        # it runs inside `mkGoUI`'s own check phase, so `nix build .#cairn-ui` gates
        # it. When a later phase gives this surface an external corpus, the second
        # tier comes back with it.

      });

      devShells = forAll (pkgs: {
        default = pkgs.mkShell ({
          # 🔴 THE SAME PIN AS CI. `pkgs.python3` here resolved to 3.14 while the
          # CI matrix was 3.12 — so the shell `shellHook` tells you to run the suite
          # in was on a DIFFERENT interpreter from the one CI runs, and a lock bump
          # would move it again silently.
          packages = [
            ((python pkgs).withPackages (ps: [ ps.pytest ]))
            pkgs.git
            # The same toolchain the package and the CI job use — see
            # `buildGoPinned` above for why it is pinned rather than inherited.
            pkgs.go_1_26
            # 🔴 THE SERVER THE POSTGRES TIER RUNS AGAINST, PINNED TO A MAJOR FOR THE
            # SAME REASON THE INTERPRETER AND THE GO TOOLCHAIN ARE. `tests/pgtest/run.sh`
            # starts one of these on a unix socket in a temp dir; the tier's whole value
            # is that it measures real SQL against a real server, so WHICH server is part
            # of the claim. `postgresql_18` rather than the unversioned `postgresql`
            # attribute: the latter follows nixpkgs' default and a lock bump would move
            # the tier to a major nothing in this repo had ever run it under — which is
            # the failure `pkgs.python3` already produced once here.
            #
            # ⚠ IT MUST AGREE WITH THE DEPLOYED SERVER'S MAJOR, AND NOTHING GATES THAT
            # ACROSS THE TWO REPOSITORIES. The manifests are in the deployment repo, so
            # no test here can read them; this comment is the only coupling. Both are 18
            # today. If you move one, move the other.
            pkgs.postgresql_18
            # `server/seed.sh` stages the store with `rsync -a --delete`, and the
            # seed tests in `tests/test_seed.py` run it for real.
            # stdenv does not provide rsync, so without this the shell only passes
            # those tests on a host that happens to carry its own (workbench gets
            # one from `~/.nix-profile`); the remote-run workspace pod has none.
            pkgs.rsync
            # `tests/conformance/run_go.sh` polls the server's `/healthz` with curl;
            # like rsync, a shell without it only works on a host that carries its own.
            pkgs.curl
          ];
          shellHook = ''
            echo "cairn dev shell — run the suite with:"
            echo "    python3 -m pytest tests -q -p no:randomly"
            echo "the Go port's own tests:"
            echo "    go test ./... && go vet ./..."
            echo "the conformance corpus against the Go server:"
            echo "    tests/conformance/run_go.sh"
            echo "and the leak gate, which must pass before any push:"
            echo "    python3 tests/leakscan.py --self-test && python3 tests/leakscan.py"
          '';
        }
        # 🔴 A NON-C LOCALE, SUPPLIED RATHER THAN BORROWED FROM THE HOST.
        # `TestSeedPushVerdict::test_a_README_beside_a_lowercase_sibling_survives_a_UTF8_LOCALE`
        # needs `LC_ALL=en_US.UTF-8 sort` to collate differently from C, and fails
        # naming this variable when it cannot. On NixOS nixpkgs' glibc falls back to
        # the system's locale archive, so the test passed there with nothing set
        # here; the remote-run workspace pod has no system archive and only C.
        # Linux-only: `glibcLocales` does not exist for Darwin.
        // nixpkgs.lib.optionalAttrs (builtins.elem pkgs.stdenv.hostPlatform.system linuxSystems) {
          LOCALE_ARCHIVE = "${pkgs.glibcLocales}/lib/locale/locale-archive";
        });
      });
    };
}
