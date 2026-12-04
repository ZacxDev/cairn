"""The GO pod's image must run under the contract its Deployment assumes — DERIVED, not copied.

🔴 WHY THIS FILE EXISTS. `packages.server-image-go` is the deployed pod. A cluster running it
has a Deployment that mounts a PVC at `/data`, mounts a token at the path the server defaults
to, targets port 8102 and expects uid 65532 on the PVC. Swapping or rebuilding the image must
not require editing any of that. So the relationship this file pins is that the image's env,
uid, port and exposed port are DERIVED from the `serverEnv`/`serverUid`/`serverPort` bindings
— the single nix-side statement of the contract — rather than restated, and
`tests/test_server_deployment_defaults.py` pins those bindings and the code defaults against
what a Deployment assumes.

(History, kept short: this module was written while a PYTHON pod image existed beside this
one, and the Go image's env was `serverEnv` MINUS a named Python-only set. Its guards on that
subtraction caught three hand-written mutants the first version missed — an `Env` rebased on
the wrong binding, on a wrong-store literal, and an extra `removeAttrs` — and then two rounds
of `//`-override mutants a key-set reader missed. That is why the `Env` argument is pinned as
a WHOLE normalised string below: a guard on the words of an expression is walkable by writing
a different expression containing them. The Python image was retired, `serverEnv` emptied, and
the subtraction removed; the whole-string pin carried over.)

🔴 THIS IS A STRUCTURAL CHECK ON SOURCE, AND SAYING SO IS PART OF IT. It reads `flake.nix`, not
a built image, because building one takes minutes and this suite runs on every commit — so it
pins the DECLARATION, and CI pins that the declaration builds (and `publish-image.yml` runs the
built image before publishing). What it therefore CANNOT see is layer contents: whether
busybox's applets really land at `/bin`, whether the CA bundle is really at the path
`SSL_CERT_FILE` names, whether the binary really starts. Before deploying an image, diff it for
what this test cannot read.

🔴 AND THAT BLIND SPOT HAS ALREADY COST A CLAIM. This module's `SSL_CERT_FILE` assertion shipped
with a message asserting that without the variable the bundle would be "in the image and
unreachable". Read off the BUILT image, it is false: `pkgs.cacert` in `contents` is
root-merged, so the image has an `/etc/ssl/certs`, which is in Go's `certDirectories` — an
`x509.SystemCertPool()` probe reports the same 121 roots with the variable shipped, unset, or
pointing at a nonexistent path (0 for the same binary in an image with no roots, which is what
makes 121 a measurement). The retraction and the numbers live beside `goServerCaBundle` in
`flake.nix`; the assertion pins only what is true and checkable from source.
"""
from __future__ import annotations

import re
from pathlib import Path

import pytest

# 🔴 THE SHIPPED READERS, NEVER A COPY OF THEM. A control re-implemented from the instrument it
# validates drifts from it and then certifies the drift. `conftest.py` puts `tests/` on
# `sys.path`, which is what makes the bare-name import work.
from test_server_deployment_defaults import (  # noqa: E402
    STORE_DEFAULTS,
    flake_attrset,
    flake_cmd_script,
    flake_image_arg,
    flake_image_block,
    flake_int,
)

ROOT = Path(__file__).resolve().parents[1]
FLAKE = ROOT / "flake.nix"

#: The maker this file is about, passed explicitly to every shared reader.
GO_MAKER = "mkGoServerImage"

#: The contract a Deployment relies on — where the store is, which port the pod binds, where
#: the bearer token is read from — as VALUES, imported rather than restated. The declaration has
#: ONE home, `tests/test_server_deployment_defaults.py`; this alias keeps this file's assertions
#: in the same vocabulary.
DEPLOY_CONTRACT = STORE_DEFAULTS

#: The ONLY `Env` expression `mkGoServerImage` may hand `buildLayeredImage`,
#: whitespace-normalised. 🔴 A WHOLE STRING, NOT A KEY SET: `//` is right-biased, so an override
#: naming the right keys with wrong values — or `inherit (x) K;`, `${"K"} = …;`, an appended list
#: element, a mapper lambda — satisfies every key-based assertion while shipping a pod that
#: serves the wrong store. Each of those spellings survived a key-set reader once (measured on
#: the retired Python image's identical guard). A cosmetic reformat fails here; that is the price.
GO_IMAGE_ENV_FORM = (
    'pkgs.lib.mapAttrsToList (k: v: "${k}=${v}") (serverEnv // { PATH = serverPath; '
    'SSL_CERT_FILE = goServerCaBundle pkgs; })'
)


def flake_binding(text: str, name: str) -> str | None:
    """The right-hand side of a top-level `name = <expr>;` binding, as text.

    Anchored to a line start: an unanchored search matched the COMMENT above a binding, which
    quoted the very mutant it warned about, and read a value out of prose.
    """
    m = re.search(rf"^\s*{re.escape(name)}\s*=\s*([^;]*);\s*$", text, re.M)
    return m.group(1).strip() if m else None


@pytest.fixture(scope="module")
def flake() -> str:
    return FLAKE.read_text(encoding="utf-8")


# ---------------------------------------------------------------------------
# The controls. A zero here is indistinguishable from agreement.
# ---------------------------------------------------------------------------

class TestTheExtractorsSeeSomething:
    """🔴 READ THESE FIRST. Every assertion below is satisfiable by two empty results."""

    def test_the_go_image_block_parses(self, flake):
        block = flake_image_block(flake, GO_MAKER)
        assert block, (
            f"no `buildLayeredImage {{ … }}` block found for `{GO_MAKER}` in flake.nix. "
            f"Either the maker was renamed or the image was removed — and with no block "
            f"to read, every assertion in this module is a claim about nothing."
        )

    def test_the_bindings_parse(self, flake):
        assert flake_attrset(flake, "serverEnv") is not None, "no `serverEnv` parsed"
        assert flake_binding(flake, "goServerTools") is not None, (
            "no `goServerTools` binding parsed"
        )

    def test_the_controls_can_fail(self):
        """🔴 THE NEGATIVE HALF: the readers must refuse input where the subject is absent."""
        assert flake_binding("  goServerToolsNot = x;\n", "goServerTools") is None
        # A binding that exists reads back as its right-hand side, not as a bool.
        assert flake_binding("  goServerTools = pkgs: serverTools pkgs;\n",
                             "goServerTools") == "pkgs: serverTools pkgs"
        assert flake_image_arg("  mkGoServerImage = pkgs:\n    other {\n      Env = x;\n"
                               "    };\n", "Env", GO_MAKER) is None


# ---------------------------------------------------------------------------
# The contract.
# ---------------------------------------------------------------------------

class TestTheGoImageRunsUnderTheSameContract:

    def test_the_image_Env_is_EXACTLY_the_declared_expression(self, flake):
        """🔴 THE POD RUNS AN EXPRESSION, SO THE EXPRESSION IS WHAT IS PINNED. `serverEnv` is the
        contract's env; the image ships `serverEnv // { PATH; SSL_CERT_FILE; }` and nothing else.
        Anything else that expression does — rebasing on a literal, or writing a
        `DEPLOY_CONTRACT` name on top of `serverEnv` in any spelling — reaches the pod unread by
        every other assertion here: a pod that starts, passes its health check and serves from
        the wrong store, on a port the Service does not name, or with a compiled-in token path
        while the secret is mounted elsewhere.

        ⚠ AN INVARIANT GUARD. No wrong `Env` ever shipped from this image; the mutants were
        written by hand and watched to SURVIVE a key-set reader before the expression was
        pinned whole.
        """
        env_arg = flake_image_arg(flake, "Env", GO_MAKER)
        assert env_arg is not None, f"no `Env` argument inside `{GO_MAKER}`'s block"
        assert re.sub(r"\s+", " ", env_arg).strip() == GO_IMAGE_ENV_FORM, (
            f"the Go image's `Env` is {env_arg!r}; the declared expression is "
            f"{GO_IMAGE_ENV_FORM!r}. Every difference is a value reaching the pod that the "
            f"contract bindings do not describe, and a MISSING `PATH`/`SSL_CERT_FILE` is the "
            f"regression the toolchain guard exists for. If the pod genuinely needs another "
            f"variable, put it in `serverEnv` and say what reads it."
        )

    def test_the_pod_env_carries_NO_interpreter_variable_and_no_HOME(self, flake):
        """A Go binary reads none of CPython's knobs, and an env var nothing reads is a false
        statement about what is inside the image. `serverEnv` held `HOME` and two `PYTHON*`
        knobs for the retired Python pod (whose reader resolved `Path.home()` at import time);
        `go list -deps ./cmd/cairn-server` reaches no package that reads `$HOME` (every
        `os.UserHomeDir` call is under `internal/client`, which the server does not import).

        ⚠ AN INVARIANT GUARD: it pins that the emptied binding does not quietly refill. (The
        store-variable absence rule is `tests/test_server_deployment_defaults.py`'s.)
        """
        env = flake_attrset(flake, "serverEnv")
        assert env is not None, "no `serverEnv` parsed — see the controls"
        leaked = sorted(k for k in env if k.startswith("PYTHON") or k == "HOME")
        assert not leaked, (
            f"serverEnv sets {leaked} — the pod has no interpreter, and nothing it runs reads "
            f"$HOME. If that changed, say what reads it, and move this assertion deliberately."
        )

    def test_the_uid_derives_from_serverUid_and_is_not_root(self, flake):
        """🔴 THE IMAGE'S OWN `User`, NOT ONLY THE `let` BINDING.

        Measured on the retired Python image: `User = "0:0";` with `serverUid = 65532;` left
        the suite green while the built image reported `Config.User=0:0` and `docker run … id`
        returned `uid=0(root)`. The binding and the artefact are two different claims, and only
        one of them is what runs.
        """
        uid = flake_int(flake, "serverUid")
        assert uid is not None, "no serverUid parsed"
        user_arg = flake_image_arg(flake, "User", GO_MAKER)
        assert user_arg is not None, (
            f"no `User` argument inside `{GO_MAKER}`'s image block"
        )
        assert re.search(r"\bserverUid\b", user_arg), (
            f"the Go image's `User` is {user_arg!r} — it does not derive from "
            f"`serverUid`, so the uid the PVC was chowned for and the uid this pod runs "
            f"as can differ with nothing to say so"
        )
        assert uid != "0", "the Go image would run the pod as ROOT"

    def test_the_exposed_port_derives_from_serverPort_and_matches_what_the_server_binds(
        self, flake
    ):
        """🔴 `ExposedPorts` IS DOCUMENTATION; THE CODE DEFAULT IS THE BINDING.

        `ExposedPorts` only annotates the image. With no `CAIRN_PORT`/`SUBSYSTEM_STORE_PORT`
        anywhere in it, the Go pod binds `defaultPort`. They can disagree, and if they do
        the pod listens somewhere the Service does not name — so both are pinned, to each
        other through `serverPort`.

        ⚠ `tests/test_server_deployment_defaults.py` pins that default against
        `cmd/cairn-server/main.go` itself, so this is not circular.
        """
        port = flake_int(flake, "serverPort")
        assert port is not None, "no serverPort parsed"
        exposed = flake_image_arg(flake, "ExposedPorts", GO_MAKER)
        assert exposed is not None, f"no `ExposedPorts` inside `{GO_MAKER}`'s block"
        assert re.search(r"\bserverPort\b", exposed), (
            f"the Go image's `ExposedPorts` is {exposed!r} — a literal port here can "
            f"drift from the one the server binds"
        )
        assert port == DEPLOY_CONTRACT["port"], (
            f"the image exposes serverPort={port!r} and the pod binds "
            f"{DEPLOY_CONTRACT['port']!r} — an exposed port nothing listens on reads as a "
            f"working route"
        )

    def test_the_entrypoint_is_the_GO_SERVER_and_not_an_interpreter(self, flake):
        """🔴 THE ONE ASSERTION THAT SAYS WHICH IMPLEMENTATION IS IN THE IMAGE.

        Everything else in this file would be equally satisfied by an interpreter image
        wearing the pod's name — same env, same uid, same port. The `Cmd` is what
        distinguishes them.
        """
        cmd = flake_image_arg(flake, "Cmd", GO_MAKER)
        assert cmd is not None, f"no `Cmd` argument inside `{GO_MAKER}`'s image block"
        assert flake_cmd_script(flake, GO_MAKER) is None, (
            f"the Go image's `Cmd` is {cmd!r} and it names a `.py` script — this image "
            f"is supposed to exec the compiled server"
        )
        assert re.search(r"\bgoServer\b", cmd), (
            f"the Go image's `Cmd` is {cmd!r} — it does not name the `mkGoServer` "
            f"derivation, so what the container executes is decided somewhere this "
            f"guard cannot read"
        )
        # …and the package itself has to be IN the image, or the Cmd names a store path
        # the container does not carry: a container that does not start at all.
        contents = flake_image_arg(flake, "contents", GO_MAKER)
        assert contents is not None, f"no `contents` argument inside `{GO_MAKER}`'s block"
        assert re.search(r"\bgoServer\b", contents), (
            f"the Go image's `contents` is {contents!r} — the server package is not in "
            f"it, so `Cmd`'s absolute store path is not in the image either"
        )

    def test_the_go_image_carries_the_operational_toolchain_and_declares_a_PATH(
        self, flake
    ):
        """🔴 THE ONE GUARD HERE WITH A MEASURED ANCESTOR.

        The retired Python pod image's first version shipped the code alone: no `PATH`, no
        `sh`/`tar`/`find`/`cut`. It started, passed health checks and served, and every
        documented operation against it failed — `server/seed.sh` seeds through
        `kubectl exec … -- tar -xf -` and `server/README.md` revokes a leaked credential
        with `kubectl exec … -- sh -c 'kill -HUP 1'`. Both procedures are the POD's, not
        the interpreter's, and both survive the port: `cmd/cairn-server/main.go` installs
        a `SIGHUP` handler and logs a reload verdict, so an image with no shell would
        take away a revocation path the binary still implements.

        Two mutants are on record as having SURVIVED the whole suite on that image, and
        both are reachable here by construction — `contents` reverted to the
        code alone, and `serverPath` pointing at a directory the applets do not land in.
        Each is closed by its own assertion below, because closing one does not close
        the other: they reach the same end state (tools present and unreachable, or
        absent) by different routes.
        """
        # The tools reach `contents` — declaring a binding is not wiring it.
        contents = flake_image_arg(flake, "contents", GO_MAKER)
        assert contents is not None, f"no `contents` argument inside `{GO_MAKER}`'s block"
        assert re.search(r"\bgoServerTools\b", contents), (
            f"the Go image's `contents` is {contents!r} — `goServerTools` is not in it, "
            f"so the image has no sh/tar/find/cut: `kubectl exec … -- tar` fails and the "
            f"pod can be neither seeded nor rotated"
        )

        # …and `goServerTools` is the operational set, not an empty list wearing its name.
        tools = flake_binding(flake, "goServerTools")
        assert tools is not None, "no `goServerTools` binding parsed"
        assert re.search(r"\bserverTools\b", tools), (
            f"`goServerTools` is {tools!r} — it does not build on `serverTools`, so the "
            f"two pods' operational toolchains are stated twice and can diverge"
        )
        # 🔴 THIS IS THE ASSERTION THE ROOTS ACTUALLY DEPEND ON. `pkgs.cacert` in
        # `contents` is what root-merges an `/etc/ssl/certs` into the image, and that
        # directory — not `$SSL_CERT_FILE` — is what `crypto/x509` finds the roots
        # through; measured, and retracted in place beside `goServerCaBundle` in
        # `flake.nix`. Drop it and the image has no `/etc` at all.
        assert re.search(r"\bcacert\b", tools), (
            f"`goServerTools` is {tools!r} — no CA bundle. Without it the image carries "
            f"no `/etc/ssl/certs` and no bundle at any path Go's `crypto/x509` reads, so "
            f"`internal/identity/jwks.go`'s https fetch has no roots to verify against"
        )

        # That `PATH` and `SSL_CERT_FILE` reach this image's `Env`, bound to `serverPath`
        # and `goServerCaBundle`, is
        # `test_the_image_Env_is_EXACTLY_the_declared_expression`'s — it pins the whole
        # expression, so a second reader here would be the duplicated predicate this
        # repository already has a rule about. What is left for this test is where the
        # applets actually land. The literal is deliberate: the point is to fail when
        # somebody changes the layout without changing this.
        m = re.search(r'^\s*serverPath\s*=\s*"([^"]+)"\s*;', flake, re.M)
        assert m and m.group(1) == "/bin", (
            f"serverPath is {m.group(1) if m else None!r}, but busybox's applets land at "
            f"/bin in the built image — a PATH pointing elsewhere leaves them present "
            f"and unreachable"
        )

    def test_the_pod_image_does_not_reuse_another_images_name(self, flake):
        """Two images with one `name` is a tag collision in whatever registry gets both, and
        `docker load` of the second silently replaces the first. `cairn-store` is the retired
        Python pod's package name, which still holds published images consumers may pin.

        ⚠ AN INVARIANT GUARD."""
        go = flake_image_arg(flake, "name", GO_MAKER)
        ui = flake_image_arg(flake, "name", "mkGoUIImage")
        assert go and ui, f"image names did not parse: pod={go!r} ui={ui!r}"
        assert go != ui
        assert go.strip('"') != "cairn-store", (
            "the pod image is named `cairn-store`, the retired Python pod's package — pushing "
            "it would publish over images consumers may still pin"
        )
