# mpm Master Makefile
# Usage: make <target>
#
# TWO DISTINCT LOCATIONS. Keeping them distinct is a safety property, not a
# layout preference — see BUILD_DIR below.
#
#   $(BUILD_DIR)   = .build/bin/   DEVELOPER BUILD ARTIFACTS. Relative to the
#                                    checkout, so every worktree gets its own.
#                                    Never installed, never executed by a service.
#
#   $(PREFIX)/bin/ = $HOME/.mpm/bin/  RUNTIME INSTALL. What systemd ExecStart,
#                                    ~/.local/bin symlinks, and agent
#                                    integrations execute. PREFIX defaults to
#                                    the mpm data-root convention; override with
#                                    `make install PREFIX=/somewhere`.
#
# THE REASON THEY ARE SEPARATE. The canonical install IS a git checkout at
# $HOME/.mpm. While BUILD_DIR was the relative path `bin`, that made
# `$(BUILD_DIR)` and `$(PREFIX)/bin` the same directory whenever the checkout
# was the prefix — so `make build` overwrote the running scheduler's binary
# and `make clean` deleted it outright. `make build` is now incapable of
# touching the install.
#
# Targets:
#   make build               - Build all five binaries to .build/bin/
#                              (mpm, mpm-mcp, mpm-scheduler, mpm-critic, mpm-telemetry)
#   make install             - PROMOTE .build/bin/* to $(PREFIX)/bin/ (deployment)
#   make service-scheduler   - Install mpm-scheduler systemd USER unit
#                              (fails on encrypted home dirs — use install.sh instead)
#   make service             - Alias for service-scheduler
#   make clean               - Remove .build/ (never touches $(PREFIX))
#   make test                - Run tests
#   make lint                - Run golangci-lint (advisory; not CI-gated)
#   make help                - Show this help
#
# RECOMMENDED INSTALL PATH:
#   ./install.sh
# This single command builds, installs binaries at $HOME/.mpm/bin/,
# creates ~/.local/bin symlinks for `mpm` and `mpm-mcp`, installs the
# USER-level systemd unit, registers with OpenClaw if present, and
# validates end-to-end. No sudo required. See INSTALL.md for full details.

BINARY_NAME := mpm
MCP_BINARY  := mpm-mcp
SCHED_BINARY := mpm-scheduler
CRITIC_BINARY := mpm-critic
TELEMETRY_BINARY := mpm-telemetry
UPDATE_BINARY := mpm-update
# Gateway is a separate executable built from the nested gateway/ Go module
# (imported with full history for issue #315); it lives beside mpm in bin/.
GATEWAY_BINARY := mpm-gateway
# The linter is run with `go run ./cmd/mpm-lint`, so it is not installed
# as a binary — but it IS an MPM binary a reviewer can run, and it reads
# the repository's own source. The reviewer's isolation covers it.
LINT_BINARY := mpm-lint
# Developer build output. RELATIVE on purpose: it must follow the checkout
# into whatever worktree or scratch clone is being built, so two checkouts
# never share artifacts and a build here can never land in someone else's
# install.
#
# The leading dot is load-bearing as documentation: `.build/bin` reads as
# scratch even when the checkout IS $HOME/.mpm, which is precisely the case
# where the old value (`bin`) silently aliased the live install directory.
BUILD_DIR   := .build/bin
# Canonical install prefix: $HOME/.mpm (matches DATA_ROOT in install.sh).
# Override with `make install PREFIX=/somewhere` for non-standard layouts.
PREFIX      ?= $(HOME)/.mpm
SERVICE_NAME := mpm-scheduler
SERVICE_SRC  := contrib/systemd/$(SERVICE_NAME).service.user
SERVICE_DST := $(HOME)/.config/systemd/user/$(SERVICE_NAME).service

TELEMETRY_SERVICE_NAME := mpm-telemetry
TELEMETRY_SERVICE_SRC := contrib/systemd/$(TELEMETRY_SERVICE_NAME).service.user
TELEMETRY_SERVICE_DST := $(HOME)/.config/systemd/user/$(TELEMETRY_SERVICE_NAME).service

# Find go: prefer $PATH, fall back to common install locations.
# Allows `make` to work in non-interactive shells (CI, subshells) where
# ~/.bashrc isn't sourced.
GO := $(shell command -v go 2>/dev/null || echo /usr/local/go/bin/go)

# BUILD PROVENANCE — one convention for every MPM binary.
#
# The provenance stamped into a binary (product version, source commit,
# dirty-build flag, build type) is decided by scripts/build-provenance.sh
# and read from the VERSION file at the repository root. That script is
# the single source of truth, so `make build`, the CI build and the build
# install.sh performs (which reaches its binaries through `make build`)
# all stamp identical values.
#
# The stamp targets internal/buildinfo, the package every binary links.
# An earlier revision stamped `main.buildVersion`, a symbol only two of
# the five binaries declared — so the stamp was a silent no-op in the
# other three.
#
# The script resolves the repository root from its own location, so it
# works from any working directory.
BUILD_PROVENANCE := $(dir $(lastword $(MAKEFILE_LIST)))scripts/build-provenance.sh
MPM_BUILD_VERSION      := $(shell $(BUILD_PROVENANCE) version)
MPM_BUILD_COMMIT       := $(shell $(BUILD_PROVENANCE) commit)
MPM_BUILD_SHORT_COMMIT := $(shell $(BUILD_PROVENANCE) short-commit)
MPM_BUILD_DIRTY        := $(shell $(BUILD_PROVENANCE) dirty)
MPM_BUILD_TYPE         := $(shell $(BUILD_PROVENANCE) build-type)
# The build time is captured once, when make starts, and stamped into the
# binaries it builds. SOURCE_DATE_EPOCH wins when it is set, so a
# reproducible build reports the time the builder asked for.
MPM_BUILD_EPOCH        := $(shell $(BUILD_PROVENANCE) build-epoch)
VERSION      := $(MPM_BUILD_VERSION)
BUILD_LDFLAGS := -ldflags "$(shell $(BUILD_PROVENANCE) ldflags)"
CGO_CFLAGS := -DSQLITE_ENABLE_FTS5=1
CGO_LDFLAGS := -lm
# Run filter for make test-release; override with `make test-release RUN='-run TestFoo'`.
RELEASE_RUN ?=

# Where `make install-hooks` writes the git hook. Uses git's own answer so
# a repository that has relocated its hooks (core.hooksPath) is honoured
# rather than silently written to the wrong place. Overridable so tests can
# redirect it into a sandbox.
GIT_HOOKS_DIR ?= $(shell git rev-parse --git-path hooks 2>/dev/null || echo .git/hooks)

# The pre-commit guard subset for the nested tools module, and the guards
# that must never drop out of it. Both are Make variables rather than
# inline recipe text so TestBuildConfig_ToolsGuardSubsetIsNonVacuous can
# read the exact regex the gate runs and prove it is not empty.
#
# Why a subset rather than the whole module: the full module is ~50s, and
# no single test dominates it (the cost is spread across hundreds of
# DB-backed tests, each 0.1-0.9s). A subset can therefore not be
# meaningfully sped up by excluding "slow" tests, and the guards
# themselves are the part that must never be allowed to rot. Measured:
# this subset is 0.25s of test time, ~2.6s wall including compilation.
TOOLS_GUARD_RUN := TestOutputPolicy_OnlyMCPEnforces|TestParity_AllActionTools_LockEverySurface|TestAdapterCallsites_MatchGoSchema|TestGuardScopes_
# The three cross-surface guards. TestParity_ prefix and TestGuardScopes_
# are intentionally absent here: the first is covered by the
# AllActionTools sweep, the second tests the scope resolution the other
# three depend on. Both are in TOOLS_GUARD_RUN above.
TOOLS_REQUIRED_GUARDS := TestOutputPolicy_OnlyMCPEnforces TestParity_AllActionTools_LockEverySurface TestAdapterCallsites_MatchGoSchema

# The subprocess-isolation guards. Note which test is which — this is the
# single most important detail in this block, and getting it wrong produces
# a gate that is green and useless:
#
#   TestNoUnisolatedMPMSubprocess
#       THE scanner. It walks the repository and parses every _test.go
#       file, so a violation FAILS the commit regardless of which package
#       introduced it. This is the only test that can catch a bad
#       subprocess in code it has never seen.
#   TestScannerDetectsKnownBadForm
#       does NOT scan the repository. It runs the scanner's classification
#       logic against in-memory fixtures only — it proves the scanner
#       CATCHES known-bad shapes, not that it CATCHES YOUR shape. A gate
#       that runs only this test passes on a repository containing an
#       arbitrary unisolated subprocess.
#   TestEnv* / TestWithExtraOverridesBlank
#       assert the sanctioned helper is actually safe. Cheap (env-map and
#       path-string assertions, no subprocess, no DB).
TESTENV_GUARD_RUN := TestNoUnisolatedMPMSubprocess|TestScannerDetectsKnownBadForm|TestEnvSurvivesHostileParent|TestEnvIsolatesUnderRepoCwd|TestEnvHasNoDuplicateKeys|TestWithExtraOverridesBlank
# Both must be present. Without the scanner the gate catches nothing; with
# only the scanner a regression in the helper goes unnoticed, because the
# scanner's fixtures only assert that bad forms are REJECTED, never that
# the sanctioned escape hatch is SAFE. The two failures are independent
# and each is silent on its own.
TESTENV_REQUIRED_GUARDS := TestNoUnisolatedMPMSubprocess TestScannerDetectsKnownBadForm

# Floor on the number of tests `test-scripts` must collect. `unittest`
# exits 0 when it discovers nothing, so a directory rename, a broken
# importable-path, or a pattern typo would turn the gate into a silent
# pass — the same failure shape as the gate having never been wired at
# all. This is the Python analogue of the TOOLS_REQUIRED_GUARDS /
# TESTENV_REQUIRED_GUARDS checks above. Measured population: 139 tests.
# The floor is deliberately well below that so ordinary test removal
# does not trip it; it exists to catch a gate that has stopped seeing
# anything.
SCRIPTS_TEST_MIN_TESTS := 50

# Floor on the number of tests `test-release` must collect. `go test
# -list` exits 0 when the regex matches nothing, so a renamed test or
# a moved package would turn `release-gate` into a silent pass — the
# same failure shape `SCRIPTS_TEST_MIN_TESTS` guards against for
# scripts/tests/. Measured population: 26 tests. The floor is well
# below that so ordinary test removal does not trip it; it exists to
# catch a release_acceptance that has been silently emptied.
RELEASE_TEST_MIN_TESTS := 20

# Floor on the number of tests `test-bench` must collect. The same
# silent-pass class of failure as SCRIPTS_TEST_MIN_TESTS: an empty
# `unittest discover` returns 0 and the gate would pass without
# running anything. The floor is set well below the measured
# population (75 at 2026-10-19) so ordinary test removal does not
# trip it; it exists to catch a gate that has stopped seeing
# anything.
BENCH_TEST_MIN_TESTS := 50

# Floors for the two agent_installation gates. Same reasoning as
# SCRIPTS_TEST_MIN_TESTS: `python3 -m unittest discover` and
# `node --test` both exit 0 when they collect nothing, so a directory
# rename or a pattern change would turn either gate into a silent pass.
#
# MEASURED POPULATIONS — 2026-10-27, after the OpenCode-only adapter
# removal (the Claude Code / Pi / Hermes / OpenClaw adapters and
# their suites were retired). The command and its output are recorded
# here so a future reader can REPRODUCE the number instead of trusting
# it. A floor is always set a small margin BELOW the measured
# population: high enough that a gate which has stopped seeing
# anything trips, low enough that ordinary test removal does not.
#
#   $ cd agent_installation && python3 -m unittest discover tests
#   Ran 452 tests                           <- the umbrella suite
#
#   $ cd agent_installation/mpm-opencode && python3 -m unittest discover tests
#   Ran 119 tests                            <- the per-adapter suites
#
#   $ cd agent_installation/mpm-opencode && node_modules/.bin/tsc -p tsconfig.tests.json
#   $ node --test --test-reporter=tap $(ls tests-build/*.test.js | sort)
#   # pass 89                                <- the per-adapter TS suite
#
# The umbrella measured 443 immediately after the removal and 452 once
# PR #133 (the host-independent installation-preservation carrier) was
# merged into main: it contributes 9. The floor below is unchanged at
# 300 — it was set against the 443 measurement with a deliberate
# margin, and a margin that does not trip on ordinary test removal is
# the property that matters, not the tightest possible number.
#
# BEFORE the removal the populations were: umbrella 494; per-adapter
# Python mpm-claude-code 68, mpm-hermes 38, mpm-memory-openclaw 13,
# mpm-opencode 119, mpm-pi 74 (312 total); per-adapter JS
# mpm-memory-openclaw 143, mpm-auto-mode-persona-openclaw 21 (164
# total). Those adapters are retired; only the OpenCode numbers above
# survive.
AGENT_INSTALL_TEST_MIN_TESTS := 300
AGENT_ADAPTER_TEST_MIN_PY_TESTS := 100
AGENT_ADAPTER_TEST_MIN_TS_TESTS := 15
# Adapters whose Python suites are reachable via `unittest discover`.
# Every directory with a tests/ package is listed explicitly; a new
# adapter must be added here or it is silently skipped.
AGENT_ADAPTERS := mpm-opencode mpm-claude-code
# Adapters that additionally ship a `node --test` suite.
#
# DECISION (Session A's adjudication on PR #126, 2026-10-27): the
# JavaScript adapter family was retired WITH its adapters
# (mpm-memory-openclaw: 143 passing tests; mpm-auto-mode-persona-
# openclaw: 21). No JavaScript adapter family remains.
#
# The empty state is DECLARED here, not accidental. It is deliberately
# NOT a "floor of 0" — that would be a gate which can never fail —
# and NOT a silently deleted branch, which would hide the fact that a
# language family left the gate. The recipe below refuses to continue
# if a JavaScript suite ever appears without being wired in here.
#
# If a JavaScript adapter is added back: fill in AGENT_ADAPTERS_JS
# AND set AGENT_ADAPTER_TEST_MIN_JS_TESTS to a measured pass-count
# floor (count the suite, then set the floor just below it).
AGENT_ADAPTERS_JS :=
AGENT_ADAPTERS_JS_EMPTY_REASON := retired with the Pi / Hermes / OpenClaw adapter removal (2026-10-27)
# Pass-count floor for the JavaScript adapter family. INTENTIONALLY
# EMPTY while AGENT_ADAPTERS_JS is empty: there is no measured
# population to floor, and the recipe treats "JavaScript list
# non-empty but floor unset" as a FATAL, so this cannot drift into a
# silent pass.
AGENT_ADAPTER_TEST_MIN_JS_TESTS :=
# Adapters whose suites are written in TypeScript and are compiled
# to JavaScript by the local `node_modules/.bin/tsc` before the
# standard `node --test` invocation runs. Every entry here MUST
# ship a `tsconfig.tests.json` so the compile inputs are pinned;
# AGENT_ADAPTER_TEST_MIN_TS_TESTS is the per-suite pass-count
# floor and the B1 gate's trip wire (the suite cannot disappear
# without tripping it). The Python families still run through
# AGENT_ADAPTERS — the TS gate runs ONLY the TypeScript suite.
AGENT_ADAPTERS_TS := mpm-opencode

.PHONY: all assert-build-dir-safe print-build-dir print-build-provenance build install install-hooks service-scheduler service-telemetry service uninstall-service gen-cli test test-bench test-release test-release-remote-bash test-race release-gate test-core-precommit test-tools test-tools-race test-tools-precommit test-testenv test-testenv-race test-testenv-precommit test-scripts test-agent-installation test-agent-adapters lint help clean refresh-installed check-installed-drift check-installed docs-check test-docs-check

all: build

# Refuse to run any target that writes to $(BUILD_DIR) unless the resolved
# build output is a scratch subdirectory of THIS checkout.
#
# This is defence in depth. The current value is already safe, but a future
# edit that reintroduced `BUILD_DIR := bin` would re-merge the checkout and
# the install — and only in the one layout that matters (checkout == PREFIX,
# i.e. the canonical $HOME/.mpm). This turns that into a loud failure.
#
# Checked on RESOLVED paths (realpath -m), never on the literal strings. The
# old guard compared `"$(BUILD_DIR)" != "$(PREFIX)/bin"` — "bin" and
# "/home/v/.mpm/bin" are never string-equal, so that comparison passed while
# the two names denoted the same directory.
#
# `realpath -m "$(BUILD_DIR)"` resolves a relative BUILD_DIR against the
# recipe's cwd, which make guarantees is $(CURDIR). It deliberately does NOT
# prepend $(CURDIR) by string concatenation: that mangles an already-absolute
# BUILD_DIR into "$(CURDIR)//some/abs/path".
.PHONY: assert-build-dir-safe
assert-build-dir-safe:
	@_abs_build=`realpath -m "$(BUILD_DIR)"`; \
	 _abs_prefix=`realpath -m "$(PREFIX)"`; \
	 case "$$_abs_build" in \
	    /|"$(CURDIR)"|"$$_abs_prefix"|"$$_abs_prefix/bin") _why="it IS the checkout root or the live install directory" ;; \
	    "$(CURDIR)"/*) ;; \
	    *) _why="it is not a subdirectory of this checkout" ;; \
	 esac; \
	 if [ -n "$$_why" ]; then \
	    echo "REFUSING to build: BUILD_DIR resolves to '$$_abs_build' because $$_why." >&2; \
	    echo "  Build output must be a scratch subdirectory of this checkout ($(CURDIR))." >&2; \
	    echo "  It must not be the checkout root, nor \$$(PREFIX) = $$_abs_prefix," >&2; \
	    echo "  nor \$$(PREFIX)/bin — writing there would make an ordinary" >&2; \
	    echo "  build mutate the install that the running services execute." >&2; \
	    exit 1; \
	 fi

# Build developer artifacts to $(BUILD_DIR) (= .build/bin/).
#
# THIS TARGET CANNOT DEPLOY. Its only output is $(BUILD_DIR), which is not
# $(PREFIX)/bin even when the checkout IS $(PREFIX). Publishing to the runtime
# install is exclusively `make install`'s job.
#
# Requires CGO for mattn/go-sqlite3 with FTS5 support.
# mpm-critic is invoked by mpm-scheduler as a payload handler
# (kind=critic_audit) — built alongside the other daemons so a
# single `make build` produces a complete installable set.
#
# Pre-build cleanup: if $(BUILD_DIR)/mpm exists but is NOT a compiled
# ELF (e.g. a legacy wrapper script left by an older install.sh that
# separated mpm into wrapper + mpm.real), Go will refuse to overwrite
# a non-object file at the same path. Detect and remove the stale
# wrapper so `make build` works standalone on already-installed repos.
# The corresponding cleanup in install.sh also removes any leftover
# mpm.real and mpm.pre-wrapper.* sidecars from older installs.
build: assert-build-dir-safe
	@mkdir -p $(BUILD_DIR)
	@if [ -f "$(BUILD_DIR)/$(BINARY_NAME)" ] \
	   && head -c 2 "$(BUILD_DIR)/$(BINARY_NAME)" 2>/dev/null | grep -q '^#!'; then \
	    echo "  removing stale wrapper at $(BUILD_DIR)/$(BINARY_NAME)"; \
	    rm -f "$(BUILD_DIR)/$(BINARY_NAME)"; \
	fi
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) build -tags fts5 $(BUILD_LDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME)    ./cmd/mpm
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) build -tags fts5 $(BUILD_LDFLAGS) -o $(BUILD_DIR)/$(MCP_BINARY)   ./cmd/mpm-mcp
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) build -tags fts5 $(BUILD_LDFLAGS) -o $(BUILD_DIR)/$(SCHED_BINARY) ./cmd/mpm-scheduler
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) build -tags fts5 $(BUILD_LDFLAGS) -o $(BUILD_DIR)/$(CRITIC_BINARY) ./cmd/mpm-critic
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) build -tags fts5 $(BUILD_LDFLAGS) -o $(BUILD_DIR)/$(TELEMETRY_BINARY) ./cmd/mpm-telemetry
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) build -tags fts5 $(BUILD_LDFLAGS) -o $(BUILD_DIR)/$(UPDATE_BINARY) ./cmd/mpm-update
	@GO_BIN="$(GO)" bash scripts/build-gateway-binary.sh "$(BUILD_DIR)/$(GATEWAY_BINARY)" "$(BUILD_DIR)/$(MCP_BINARY)"
	@echo "🤖 Built $(BUILD_DIR)/$(BINARY_NAME), $(BUILD_DIR)/$(MCP_BINARY), $(BUILD_DIR)/$(SCHED_BINARY), $(BUILD_DIR)/$(CRITIC_BINARY), $(BUILD_DIR)/$(TELEMETRY_BINARY), $(BUILD_DIR)/$(UPDATE_BINARY), and $(BUILD_DIR)/$(GATEWAY_BINARY) (mpm-alpha)"

# Print the ABSOLUTE resolved build output directory, one line, nothing else.
#
# install.sh consumes this so the installer can never drift from the
# Makefile's idea of where `make build` puts its output — the two used to
# hardcode `bin/` in parallel, and a one-sided edit silently pointed the
# installer at a directory that no longer existed.
.PHONY: print-build-dir
# Machine-readable query: callers (install.sh) capture stdout in a
# variable and require it to be a single absolute path.
#
# Use $(info ...) rather than a recipe line. A recipe is SUPPRESSED
# under `make -n` — it prints the command text instead of running it —
# and GNU make propagates MAKEFLAGS to sub-makes, so install.sh's nested
# `make print-build-dir` inherits `-n` when the installer runs from
# inside a recipe (e.g. `make -n test` -> test-agent-installation ->
# install.sh, which is exactly what the build-config guard test does).
# With a recipe, that produced `realpath -m "..."` instead of the path,
# and the install aborted with "could not determine build output
# directory".
#
# $(info ...) at top level would fire on EVERY make invocation, which is
# unacceptable. Instead use a variable-expansion recipe: make prints the
# EXPANDED text even under -n, so we expand `realpath` via $(shell) at
# parse time and the recipe just echoes an already-resolved literal.
BUILD_DIR_ABS := $(shell realpath -m "$(CURDIR)/$(BUILD_DIR)")

print-build-dir:
	@echo '$(BUILD_DIR_ABS)'

# Machine-readable query: the provenance stamped into the binaries this
# checkout builds. install.sh captures it and exports it to the agent
# reconciliation step, so the managed block an installer writes can
# identify the exact MPM build it came from.
#
# Same shape as print-build-dir: a single "key=value" block on stdout,
# one key per line, no decoration.
.PHONY: print-build-provenance
print-build-provenance:
	@echo 'MPM_BUILD_VERSION=$(MPM_BUILD_VERSION)'
	@echo 'MPM_BUILD_COMMIT=$(MPM_BUILD_COMMIT)'
	@echo 'MPM_BUILD_SHORT_COMMIT=$(MPM_BUILD_SHORT_COMMIT)'
	@echo 'MPM_BUILD_DIRTY=$(MPM_BUILD_DIRTY)'
	@echo 'MPM_BUILD_TYPE=$(MPM_BUILD_TYPE)'
	@echo 'MPM_BUILD_EPOCH=$(MPM_BUILD_EPOCH)'

# DEPLOY: promote the developer artifacts in $(BUILD_DIR) to the runtime
# install at $(PREFIX)/bin/. This is the ONLY target that writes there.
#
# Promotion is unconditional. The previous version guarded the copy with
# `[ "$(BUILD_DIR)" != "$(PREFIX)/bin" ]` and, when the strings differed,
# printed "(bin/ is the canonical location; no copy needed)". That branch was
# unreachable as written: "bin" and "/home/v/.mpm/bin" are never string-equal,
# so from the canonical checkout (which IS $(PREFIX)) the copy branch ran
# unconditionally — and copied each file onto itself. A no-op that only
# appears to no-op is worse than no guard, because it reads as a proof of
# "nothing to do" while the live install is being rewritten by `make build`
# two targets earlier.
#
# Same-directory is now a HARD ERROR rather than a skip. If build output and
# install target ever resolve to one directory again, promotion must stop and
# say so; silently succeeding would report a deployment that did not happen.
# The comparison is on `realpath -m` RESOLVED paths, so it also catches the
# symlinked-BUILD_DIR variants the old string test missed.
#
# No sudo — $(PREFIX) is always user-writable.
#
# 2026-09-14 release-pass: this target is intended for development
# workflows. For the canonical user-facing install — including
# ~/.local/bin/mpm symlinks, PATH integration, and the user-level
# systemd unit — run ./install.sh. Both routes produce the same canonical
# layout ($(PREFIX)/bin/) for the binaries themselves; install.sh adds the
# PATH surface that `make install` does not.
install: build refresh-installed install-runtime-assets install-reviewer-agent
	@echo "🚀 Deploying $(BUILD_DIR)/* -> $(PREFIX)/bin/"
	@echo "   (this REPLACES the live install binaries — it is not a build)"
	@mkdir -p $(PREFIX)/bin
	@# The promotion library is bash (it uses arrays), while make recipes run
	@# under /bin/sh — dash on Debian/Ubuntu, which cannot parse them. This
	@# whole recipe body therefore executes under bash explicitly rather than
	@# inheriting make's SHELL. Everything before the `if` was POSIX and is
	@# unchanged; only the transaction needed bash.
	@bash -e -c '\
	  _src_dir=`realpath -m "$(BUILD_DIR)"`; \
	  _dst_dir=`realpath -m "$(PREFIX)/bin"`; \
	  if [ "$$_src_dir" = "$$_dst_dir" ]; then \
	    echo "    FAIL: build output ($$_src_dir) and install target ($$_dst_dir)" >&2; \
	    echo "    are the same directory, so there is nothing to promote. Refusing" >&2; \
	    echo "    rather than reporting a deployment that did not happen. Fix" >&2; \
	    echo "    BUILD_DIR ($(BUILD_DIR)) or PREFIX ($(PREFIX)) and re-run." >&2; \
	    exit 1; \
	  fi; \
	  echo "==> deploying (all five land as one transaction; a failure restores the previous set)"; \
	  . scripts/lib/binary_transaction.sh; \
	  _rc=0; \
	  mpm_promote_binaries "$(BUILD_DIR)" "$(PREFIX)/bin" || _rc=$$?; \
	  if [ $$_rc -ne 0 ]; then \
	    echo "    FAIL: transactional binary promotion did not complete (rc=$$_rc)." >&2; \
	    if [ $$_rc -eq 11 ]; then \
	      echo "    The rollback was INCOMPLETE: the previous binary set is NOT fully" >&2; \
	      echo "    restored. The recovery material and the manual command are named" >&2; \
	      echo "    above; do NOT delete the rollback directory. Nothing is deployed." >&2; \
	    else \
	      echo "    See the error above: the previous binary set has been restored and" >&2; \
	      echo "    $(PREFIX)/bin/ matches its pre-install state exactly. Nothing is" >&2; \
	      echo "    deployed; re-run make install." >&2; \
	    fi; \
	    exit 1; \
	  fi; \
	  echo "    (deployed $(BUILD_DIR)/ to $(PREFIX)/bin/)"'
	@echo "✓ Installed binaries at $(PREFIX)/bin/: $(BINARY_NAME) $(MCP_BINARY) $(SCHED_BINARY) $(CRITIC_BINARY) $(TELEMETRY_BINARY) $(GATEWAY_BINARY)"
	@echo ""
	@echo "ℹ  For the full user install (PATH symlinks + systemd unit),"
	@echo "    run: ./install.sh"

# Install the ISOLATED REVIEWER agent definition into the host's agent
# directory.
#
# WHY THIS IS A DEPLOYMENT STEP. The reviewer's isolation from the
# production MPM substrate is enforced by the reviewer's PERMISSION
# rules, and those rules exist only if the definition is INSTALLED. A
# definition that lives only in the repository is not an isolation: a
# fresh install would have no reviewer definition at all, and the
# isolation would be a document rather than a mechanism.
#
# The installed copy is MPM-OWNED state under ~/.config/opencode/agents/,
# so it is refreshed from the canonical template on every install — a
# stale copy is a weaker isolation in force than the one the repository
# defines. The guard test
# agent_installation/tests/test_reviewer_isolation_denies_every_mpm_tool.py
# fails when the installed copy drifts from the template.
#
# This is a DEPLOYMENT action, so it is wired into `install` and nowhere
# else. `make build` must never run it.
REVIEWER_AGENT_INSTALLER := agent_installation/mpm-opencode/scripts/install_reviewer_agent.py

.PHONY: install-reviewer-agent
install-reviewer-agent:
	@echo "==> installing the isolated reviewer agent definition"
	@python3 $(REVIEWER_AGENT_INSTALLER) --force \
	    || { echo "    FAIL: the reviewer agent definition was not installed." >&2; \
	         echo "    A review subagent would run with the parent's tool surface," >&2; \
	         echo "    which is the incident this definition exists to prevent." >&2; \
	         exit 1; }

# Provision the runtime DEFINITION assets — mode/, persona/, drills/ — into
# the runtime root, as installable copies rather than as tracked source that
# happens to sit at the runtime root.
#
# WHY THIS EXISTS SEPARATELY FROM `install`. The binaries load mode/persona/
# drills from $MPM_WORKSPACE at runtime (internal/core/router.go:97-98,
# internal/core/mode.go:44, cmd/mpm/drill_cmds.go:96). They worked when the
# canonical checkout WAS ~/.mpm and those directories were git-tracked source
# read in place. Nothing ever copied them. This target supplies that copy so a
# pure runtime root needs no repository tree.
#
# Ownership is reconciled, not overwritten: locally modified definitions are
# preserved, untouched ones refresh from upstream, custom files are never
# touched. See scripts/install_runtime_assets.py for the case table.
#
# This is a DEPLOYMENT action, so it is wired into `install` and nowhere
# else. `make build` must never run it, and neither `make test` nor
# `make release-gate` may: those gates are required to leave every real
# runtime asset byte-identical.
RUNTIME_ASSETS_SCRIPT := scripts/install_runtime_assets.py

.PHONY: install-runtime-assets
install-runtime-assets:
	@echo "==> reconciling runtime definitions (mode/ persona/ drills/) into $(PREFIX)"
	@python3 $(RUNTIME_ASSETS_SCRIPT) \
	    --source-root "$(CURDIR)" \
	    --runtime-root "$(PREFIX)" \
	    || { echo "    FAIL: runtime-asset reconciliation failed." >&2; \
	         echo "    Binaries are installed, but mode/persona/drills definitions may" >&2; \
	         echo "    be unprovisioned or in a conflicted state. Resolve the reported" >&2; \
	         echo "    problem before relying on routing or drills." >&2; \
	         exit 1; }

# Install the mpm-scheduler systemd user service.
# The unit targets the canonical ~/.mpm layout (%h/.mpm for the working
# directory, binary, workspace, DB, backups). Override paths via:
#   1. Drop-in:  systemctl --user edit mpm-scheduler
#   2. Env file: ~/.config/mpm/mpm.env  (sourced as EnvironmentFile=-)
# mpm-mcp is intentionally NOT shipped as a systemd unit — it's spawned
# by MCP hosts (Claude Code, OpenClaw) as a stdio child process.
#
# ⚠  This target installs a USER-level systemd unit. It silently fails
#    on hosts with encrypted home directories (eCryptfs/LUKS). For the
#    full install flow (PATH symlinks, MCP registration, validation),
#    use install.sh instead.
service-scheduler:
	@echo "⚠  This target installs a USER-level systemd unit."
	@echo "   It silently fails on encrypted home directories."
	@echo "   For the full install flow, use: install.sh"
	@echo ""
	@install -Dm644 $(SERVICE_SRC) $(SERVICE_DST)
	@systemctl --user daemon-reload
	@echo "✓ Installed $(SERVICE_DST)"
	@echo ""
	@echo "  Next steps:"
	@echo "    systemctl --user enable --now $(SERVICE_NAME)"
	@echo "    systemctl --user status $(SERVICE_NAME)"
	@echo "    journalctl --user -u $(SERVICE_NAME) -f"

# Install the mpm-telemetry systemd user service.
# Same lazy-start architecture as mpm-scheduler: designed to stay dead
# at boot on encrypted-home hosts; lock file inside encrypted tree makes
# pre-decrypt start impossible. Wake event from scheduler is the trigger.
service-telemetry:
	@echo "⚠  This target installs a USER-level systemd unit."
	@echo "   It silently fails on encrypted home directories."
	@echo ""
	@install -Dm644 $(TELEMETRY_SERVICE_SRC) $(TELEMETRY_SERVICE_DST)
	@mkdir -p $(HOME)/.mpm/run
	@systemctl --user daemon-reload
	@echo "✓ Installed $(TELEMETRY_SERVICE_DST)"
	@echo ""
	@echo "  Next steps:"
	@echo "    systemctl --user enable --now $(TELEMETRY_SERVICE_NAME)"
	@echo "    systemctl --user status $(TELEMETRY_SERVICE_NAME)"
	@echo "    journalctl --user -u $(TELEMETRY_SERVICE_NAME) -f"

# Alias for the common case.
service: service-scheduler

# Remove the installed systemd user unit. Safe to run even if not installed.
uninstall-service:
	@rm -f $(SERVICE_DST)
	-@systemctl --user daemon-reload
	@echo "✓ Removed $(SERVICE_DST) (if it existed)"

# Install the tracked pre-commit hook into this repository's git hooks
# directory. This is what scripts/pre-commit's own header tells users to
# run; the instruction existed for a long time with no corresponding
# Makefile target, so following the hook's own instructions produced
# "No rule to make target 'install-hooks'".
#
# Deliberately local and offline: it copies one tracked file and sets the
# executable bit. It performs no network action and no push. Idempotent —
# re-running overwrites the hook with the current tracked source, which is
# the point: a hook left over from an older revision gates on stale rules.
install-hooks:
	@mkdir -p "$(GIT_HOOKS_DIR)"
	@cp scripts/pre-commit "$(GIT_HOOKS_DIR)/pre-commit"
	@chmod +x "$(GIT_HOOKS_DIR)/pre-commit"
	@echo "✓ installed scripts/pre-commit -> $(GIT_HOOKS_DIR)/pre-commit"

# Regenerate the CLI command catalogue in docs/SPEC.md (sent-injected
# auto-generated block in §8). Walks r.Commands via go/ast — no
# reflection, no runtime import, source-level extraction. Idempotent.
gen-cli:
	$(GO) run ./cmd/gen-cli

# The per-test-binary wall-clock budget for the cmd/... suites.
#
# Go's default is 10 minutes per test binary. cmd/mpm is the largest
# package in the repository and, under the race detector on a two-core CI
# runner, its suite measures 530-600 seconds — 88-100% of that default.
# Measured: 529.896s at commit 06c029ba (CI run 39599085460, release
# gate) and 569.440s on a later runner for the same tree. At that budget
# the outcome of the pre-merge gate is decided by which runner the job
# lands on, not by whether the code is correct.
#
# 20m is roughly twice the worst observed run: it gives a slow runner
# real headroom while still failing a genuine deadlock or hang. This is a
# HARNESS budget only — no assertion is weakened, skipped or removed by
# it, and it changes no product behaviour. Overridable so an unusually
# slow machine can extend it without editing the Makefile.
CMD_TEST_TIMEOUT ?= 20m

# The per-test-binary wall-clock budget for the nested internal/core race
# sweep in `test-race`.
#
# internal/core is the other large pack under `-race`. A green CI run
# measured 1093s (18m13s) for the full `./...` sweep, while a ~10-15%
# slower runner hit the old 20m shared CMD_TEST_TIMEOUT at 1200s with no
# failing test and ~124 tests still queued. 20m left ~107s of headroom;
# 30m keeps the full sweep and still fails a genuine deadlock or hang.
# Independent of CMD_TEST_TIMEOUT so cmd/... retains its 20m budget.
CORE_RACE_TEST_TIMEOUT ?= 30m

# THE test entry point. One command, correct from a fresh clone.
#
# Depends on `build`, and must keep depending on it.
#
# The CLI subprocess tests shell out to $(BUILD_DIR)/mpm and
# $(BUILD_DIR)/mpm-mcp and refuse to fall back to $(PREFIX)/bin/mpm —
# correctly, because falling back would exercise the installed production
# binary instead of the code under test and turn a build-ordering mistake
# into a silent false pass. Those tests are not written to be skippable,
# so without a prior `make build` a fresh checkout reported 26 failures,
# every one of them this:
#
#     developer build artifact missing: <checkout>/.build/bin/mpm
#     Run `make build` from the repository root first.
#
# A fresh clone now needs exactly one command: `make test`.
#
# Cost of the prerequisite: Go's build cache makes a no-op rebuild of all
# five binaries 0.35s (measured), because nothing is recompiled and only
# the link step is redone. That is not worth trading for a gate that
# fails on a clean tree, so the dependency is unconditional rather than
# conditional on $(BUILD_DIR) being populated.
#
# `test-race` carries the same prerequisite for the same reason — it runs
# the same cmd/mpm tests, and leaving it out would mean the pre-merge
# gate still fails on a fresh clone. `test-release` already had it.
#
# FTS5 discipline is unchanged and still comes from one place: `build`
# carries `-tags fts5`, CGO_CFLAGS and CGO_LDFLAGS, and every recipe below
# repeats them for its own `go test` invocation. Adding `build` as a
# prerequisite does not add a second flag set; it delegates to the target
# that already owns them.
test: build
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -tags fts5 -timeout $(CMD_TEST_TIMEOUT) -v ./cmd/...
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -tags fts5 -v ./internal/telemetry/...
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -tags fts5 -v ./internal/buildinfo/...
	cd internal/core && CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -tags fts5 -v ./...
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -tags fts5 -v ./internal/scheduler/...
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -tags fts5 -v ./internal/critic/...
	$(MAKE) test-testenv
	$(MAKE) test-tools
	$(MAKE) test-scripts
	$(MAKE) test-bench
	$(MAKE) test-agent-installation
	$(MAKE) test-gateway

# Nested gateway module tests (Go 1.27.5 per gateway/go.mod; GOTOOLCHAIN=auto
# lets a core toolchain select the module-required toolchain without changing
# the root module's go directive).
.PHONY: test-gateway test-gateway-race
test-gateway:
	cd gateway && CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) GOTOOLCHAIN=auto $(GO) test -tags fts5 -short -count=1 ./...
test-gateway-race:
	cd gateway && CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) GOTOOLCHAIN=auto $(GO) test -tags fts5 -short -race -count=1 ./internal/...

# Run the pre-commit subset of internal/core tests with the same FTS5 flag
# discipline as `make test`. The pre-commit hook invokes this target rather
# than running `go test` directly so the flag set has a single source of
# truth (the Makefile CGO_CFLAGS / CGO_LDFLAGS lines) and a fresh checkout
# without a build cache still passes — the `-tags fts5` build tag alone is
# not enough; the C-level FTS5 compile flag must also be set, and that flag
# lives here, not in the hook.
#
# RUN takes a `-run` regex; defaults to the same set scripts/pre-commit was
# previously invoking directly.
test-core-precommit:
	cd internal/core && CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -short -count=1 -tags fts5 ./... \
		-run "TestSynthesis|TestReliability|TestLifecycle|TestHybrid|TestGetRecentUserTopics|TestDBSafety"

# Pre-commit gate for the nested tools module (internal/core/tools).
#
# This module is a separate Go module, so `./...` from the root does not
# reach it. It holds three cross-surface guards — MCP output-policy
# enforcement, registry/dispatcher parity, and cross-language adapter
# schema drift — all of which inspect source OUTSIDE the Go package they
# live in. Before this target existed they were named only in comments in
# scripts/pre-commit and .github/workflows/build-test.yml, and nothing
# executed them.
#
# The gate refuses to run on an empty population. `go test -run <regex>`
# exits 0 when the regex matches nothing, so a renamed test or a typo
# would silently disable the gate — the same failure shape as the guards
# themselves had. The recipe therefore expands the regex with
# `go test -list` first and fails if it resolves to zero tests, or if any
# of TOOLS_REQUIRED_GUARDS is missing from it.
test-tools-precommit:
	@cd internal/core/tools && \
	 matched=$$(CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -tags fts5 -list "$(TOOLS_GUARD_RUN)" ./ | grep -E '^Test' || true); \
	 if [ -z "$$matched" ]; then \
	   echo "[test-tools-precommit] FATAL: TOOLS_GUARD_RUN matched ZERO tests." >&2; \
	   echo "  \`go test -run\` exits 0 on an empty match, so the gate would pass" >&2; \
	   echo "  without running anything. Check for a renamed or deleted test." >&2; \
	   exit 1; \
	 fi; \
	 for guard in $(TOOLS_REQUIRED_GUARDS); do \
	   echo "$$matched" | grep -qx "$$guard" || { \
	     echo "[test-tools-precommit] FATAL: required guard $$guard is not in TOOLS_GUARD_RUN." >&2; \
	     echo "  matched instead: $$matched" >&2; \
	     exit 1; }; \
	 done; \
	 echo "[test-tools-precommit] guard population ($$(echo "$$matched" | wc -l | tr -d ' ') tests):"; \
	 echo "$$matched" | sed 's/^/    - /'; \
	 CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -short -count=1 -tags fts5 -v ./ \
		-run "$(TOOLS_GUARD_RUN)"

# Full test sweep of the nested tools module. Wired into `make test` and
# `make test-race` so a green repository-wide result can no longer be
# achieved while this module is red or untested.
#
# Explicit wall-clock budget: without -timeout, Go's 10-minute default
# decided CI run 52815716386 (attempts 1 and 2) by killing the package
# mid-suite on a slow runner even though no test was failing. The package
# runs ~700 top-level tests (~1,500 test/subtest entries); the fixture
# cost is now bounded (one template InitSchema per binary plus per-test
# schema clones, and one fixture per boundary subtest instead of one per
# forbidden action), so 20m is a hang detector with wide headroom rather
# than a schedule. Same budget as the cmd/... suites; overridable.
test-tools:
	cd internal/core/tools && CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -count=1 -tags fts5 -timeout $(CMD_TEST_TIMEOUT) -v ./...

# Race-enabled sweep of the nested tools module. Included because it is
# practical and matches the policy applied to every other module: the
# tools module dispatches registry handlers against a shared DatabaseManager
# and is exactly where a concurrency defect in the tool layer would live.
# Measured cost: ~57s.
test-tools-race:
	cd internal/core/tools && CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -race -count=1 -tags fts5 -timeout $(CMD_TEST_TIMEOUT) -v ./...

# The subprocess-isolation guard. This package is a repository SAFETY
# mechanism, not a feature, which makes its inclusion in the gate a
# correctness question rather than a coverage one: a guard that no
# target runs is not a guard, it is a file. `./...` from the root does
# not reach internal/testenv (the Makefile enumerates package roots
# explicitly, as it does for internal/telemetry and internal/scheduler),
# so these targets exist to keep the scanner and the hostile-parent
# proofs inside `make test` / `make test-race`.
#
# The scanner parses every .go file in the repository, so a violation in
# any package fails the gate even though the package containing it may
# not itself be listed here.
test-testenv:
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -count=1 -tags fts5 -v ./internal/testenv/...

test-testenv-race:
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -race -count=1 -tags fts5 -v ./internal/testenv/...

# Pre-commit subset of the subprocess-isolation guard, mirroring the
# zero-match protection `test-tools-precommit` uses.
#
# Why this target exists at all, when `go test ./...` from the repo root
# already reaches internal/testenv (it is part of the main module — only
# internal/core and internal/core/tools are nested modules): the root
# traversal runs in the CI full-sweep jobs, but NOT in this repository's
# own pre-commit hook, which calls make targets one at a time. A guard
# that only runs in CI fails a developer's commit at push time instead of
# at commit time, which is the whole point of a pre-commit gate.
#
# The scanner is fast (parses the tree once, no subprocess, no DB), so
# the cost of running it on every commit is a file walk. It is not gated
# on staged-file types on purpose: a violation can be introduced by a
# hand-edited file, and conditioning on what `git add` happened to pick up
# would make the gate's coverage depend on staging discipline.
#
# `go test -run <regex>` exits 0 when the regex matches nothing, so a
# renamed test would silently disable this gate — the same failure shape
# as the guard having never been wired at all. The recipe therefore
# resolves the population with `go test -list` and fails on an empty or
# incomplete match.
test-testenv-precommit:
	@matched=$$(CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -tags fts5 -list "$(TESTENV_GUARD_RUN)" ./internal/testenv/ | grep -E '^Test' || true); \
	 if [ -z "$$matched" ]; then \
	   echo "[test-testenv-precommit] FATAL: TESTENV_GUARD_RUN matched ZERO tests." >&2; \
	   echo "  \`go test -run\` exits 0 on an empty match, so the gate would pass" >&2; \
	   echo "  without running anything. Check for a renamed or deleted test." >&2; \
	   exit 1; \
	 fi; \
	 for guard in $(TESTENV_REQUIRED_GUARDS); do \
	   echo "$$matched" | grep -qx "$$guard" || { \
	     echo "[test-testenv-precommit] FATAL: required guard $$guard is not in TESTENV_GUARD_RUN." >&2; \
	     echo "  matched instead: $$matched" >&2; \
	     exit 1; }; \
	 done; \
	 echo "[test-testenv-precommit] guard population ($$(echo "$$matched" | wc -l | tr -d ' ') tests):"; \
	 echo "$$matched" | sed 's/^/    - /'; \
	 CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -short -count=1 -tags fts5 -v ./internal/testenv/ \
		-run "$(TESTENV_GUARD_RUN)"

# Validation gate for the Python test suites under scripts/tests/.
#
# WHY THIS TARGET EXISTS
#
# Nothing in this repository's validation path could see a Python test
# under scripts/tests/. Three separate boundaries conspired:
#
#   1. `scripts/` used to be its own Go module, so `go test ./...` from
#      the repo root could not descend into it; e28eaa9 retired that
#      module and ported its coverage to Python under scripts/tests/.
#      The nested-module shape is the same one that already forced
#      test-tools / test-tools-race and test-testenv / test-testenv-race
#      into `make test` / `make test-race`.
#   2. The Makefile's only Python invocation in its entire history was
#      `check-installed-drift` -> agent_installation's
#      tests.test_installed_block_drift. No target enumerated
#      scripts/tests/ at all.
#   3. scripts/pre-commit runs no Python whatsoever; it invokes
#      make test-core-precommit, test-tools-precommit, and
#      test-testenv-precommit, all Go.
#
# The consequence was measured, not assumed: with a deliberately failing
# test in scripts/tests/test_install_phase_binaries.py, `make test`
# exited 0, `make test-race` exited 0, `make release-gate` exited 0, and
# scripts/pre-commit exited 0 — and the sabotaged test's name appeared
# zero times in any of their logs, because none of them executed the
# file. Meanwhile that file had been reporting 2 failures and 3 errors
# since dd91fbf8 (2026-09-25) removed the shell wrapper the tests
# asserted. A green gate was reporting on a suite it never ran.
#
# SCOPE
#
# scripts/tests/ only. agent_installation/tests/ is NOT duplicated here:
# it is already owned by CI (`cd agent_installation && python3 -m unittest
# discover tests` in .github/workflows/build-test.yml), and running its
# ~36s locally as well would double the gate's cost for no additional
# signal. If that ownership ever changes, move it here rather than
# adding a third runner.
#
# Deliberately NOT wired into scripts/pre-commit: that suite costs ~16s
# against a pre-commit budget the Go subsets keep at seconds, and it is
# not a staged-file-type-guarded fast subset the way test-testenv-
# precommit is. `make test` / `make test-race` / `make release-gate` are
# the supported validation gates, and they now run it.
#
# `discover` is the same invocation CI already uses for
# agent_installation; `scripts/tests/` is a namespace package with no
# __init__.py, so `discover` only works with `tests` as a relative start
# directory from `scripts/`, not with an absolute `-s` path.
#
# NON-VACUITY GUARD
#
# See SCRIPTS_TEST_MIN_TESTS above. The recipe parses the reported test
# count and fails on an unparseable count, a zero count, or a count
# below the floor, before propagating the suite's real exit status.
#
# Depends on `build`: scripts/tests/test_build_install_separation.py,
# test_runtime_asset_provisioning.py and test_install_phase_binaries.py
# all assert against $(BUILD_DIR), so without the artifacts this target
# fails on a fresh checkout for a reason that has nothing to do with the
# scripts. Same reasoning as `test`.
test-scripts: build
	@cd scripts && out=$$(python3 -m unittest discover tests 2>&1); status=$$?; \
	  printf '%s\n' "$$out"; \
	  n=$$(printf '%s\n' "$$out" | sed -n 's/^Ran \([0-9][0-9]*\) tests\?.*/\1/p' | tail -1); \
	  if [ -z "$$n" ]; then \
	    echo "[test-scripts] FATAL: could not parse a test count from the run." >&2; \
	    echo "  A silent pass here is indistinguishable from a green suite." >&2; \
	    exit 1; \
	  fi; \
	  if [ "$$n" -lt $(SCRIPTS_TEST_MIN_TESTS) ]; then \
	    echo "[test-scripts] FATAL: collected $$n tests, floor is $(SCRIPTS_TEST_MIN_TESTS)." >&2; \
	    echo "  A rename or deletion has probably silently reduced this gate." >&2; \
	    exit 1; \
	  fi; \
	  echo "[test-scripts] collected $$n tests (floor $(SCRIPTS_TEST_MIN_TESTS))"; \
	  exit $$status

# The runtime-migration rehearsal.
#
# WHAT THIS IS
#
# The rehearsal for the migration from a Git checkout to versioned,
# Git-free runtime bundles. It builds a Git-free source export, assembles
# a bundle from it, runs the migration against an isolated simulated
# home, and asserts the properties the migration must have: the state is
# unchanged, the bundle carries no .git, the rollback works, and the live
# installation is never touched.
#
# WHY IT IS A MAKE TARGET AND NOT A LOCAL SCRIPT
#
# The rehearsal was first run as a local one-off under ~/.cache. That
# made its evidence unreproducible: nobody else could re-run it, and the
# plan that cited it lived in the same cache directory. The harness now
# lives in the repository, so `make rehearsal` is the way to reproduce
# every number the plan quotes.
#
# WHAT IT TOUCHES
#
# Nothing live. The harness has three independent detectors for that:
# a snapshot of the live tree, a strace of every syscall in the test's
# process tree, and a shim that neutralises the systemd user-manager
# operations. Starting or restarting the operator's unit IS a deployment,
# so the shim records the request instead of acting on it.
#
# The work products (the source export, the bundle, the simulated home,
# the traces) land OUTSIDE the repository, in the conventional cache
# location. That is not a matter of taste: they include a COPY of the
# source tree, and this repository has repo-wide scanners that walk
# every file under the root. The harness refuses an in-repository work
# directory (scripts/rehearsal/lib.sh).
#
# REHEARSAL_REV selects the revision. The default is the revision the
# harness was last validated against; the operator checklist requires
# re-running it against the EXACT target revision before the migration.
REHEARSAL_REV ?= 4111c46
REHEARSAL_WORK ?= $(HOME)/.cache/mpm-rehearsal

.PHONY: rehearsal rehearsal-setup
rehearsal: build
	@echo "[rehearsal] revision $(REHEARSAL_REV)"
	@REH_REV=$(REHEARSAL_REV) REH_WORK=$(REHEARSAL_WORK) \
	  bash scripts/rehearsal/run.sh

# The build half on its own: a Git-free source export and a bundle.
# Useful when the bundle is the thing under inspection.
.PHONY: rehearsal-setup
rehearsal-setup: build
	@full=$$(git rev-parse $(REHEARSAL_REV)); \
	REH_REV=$(REHEARSAL_REV) REH_WORK=$(REHEARSAL_WORK) \
	  bash scripts/rehearsal/setup.sh "$(REHEARSAL_REV)" "$$full"

# Validation gate for the Python test suites under bench/tests/ (the
# embedding benchmark harness for Issue #16).
#
# WHY THIS TARGET EXISTS
#
# `bench/tests/` ships the operator-facing test suite for the
# embedding benchmark harness. The harness itself is hermetic —
# it does not touch the live database, the live install, or any
# real provider unless the operator explicitly opts in via
# `python -m bench run --output-dir ... --config ...` — so its
# test suite is safe to run in CI without any of the live-state
# safety concerns the other gates carry.
#
# Before this target existed, the suite was reachable only by
# `cd <worktree> && python -m bench selftest`, which is not a
# gate: it has no floor on the collected test count, no
# non-vacuity guard, and no CI step. The same regression class
# as test-scripts and test-agent-installation: a suite with no
# runner is a file, not a gate.
#
# SCOPE
#
# `bench/tests/` only. The harness is a separate concern from
# the scripts and agent_installation suites; the existing
# `test-scripts` (scripts/tests/) and `test-agent-installation`
# (agent_installation/tests/) targets remain unchanged.
#
# The harness has 75 Python tests (measured 2026-10-19), broken
# down as:
#   - test_workspace_isolation.py: 9 (sentinels, symlinks, perms)
#   - test_env_scrubbing.py: 4 (scrubbed env, dangerous keys)
#   - test_corpus_provenance.py: 6 (manifest, hashes, tampering)
#   - test_fingerprint.py: 7 (regen verification, bad/missing rows)
#   - test_per_query_participation.py: 8 (positive/negative contract)
#   - test_runner_smoke.py: 5 (deterministic vectors, raw cosine)
#   - test_scoring.py: 12 (Precision/Recall/MRR/nDCG)
#   - test_embed_query.py: 13 (provider-aware query embedding)
#   - test_adversarial.py: 11 (priority-1/2/4 adversarial shapes)
#
# NON-VACUITY GUARD
#
# Same failure shape as SCRIPTS_TEST_MIN_TESTS: an empty
# `unittest discover` returns 0 and the gate would pass without
# running anything. The recipe parses the reported test count
# and fails on an unparseable count, a zero count, or a count
# below the floor, before propagating the suite's real exit
# status. The floor is BENCH_TEST_MIN_TESTS, deliberately well
# below 75 so ordinary test removal does not trip it; the
# floor exists to catch a gate that has stopped seeing anything.
#
# NO BUILD PREREQUISITE
#
# Unlike `test-scripts` and `test-agent-installation`, this
# target does not depend on `build`. The bench tests do not
# exercise the mpm binary: `python -m bench selftest` is the
# pure-Python subset of the harness's own tests. The
# integration test that DOES call the mpm binary is
# `python -m bench smoke`, which is operator-driven and not
# part of this gate.
test-bench:
	@out=$$(python3 -m unittest discover -s bench/tests -t . 2>&1); status=$$?; \
	  printf '%s\n' "$$out"; \
	  n=$$(printf '%s\n' "$$out" | sed -n 's/^Ran \([0-9][0-9]*\) tests\?.*/\1/p' | tail -1); \
	  if [ -z "$$n" ]; then \
	    echo "[test-bench] FATAL: could not parse a test count from the run." >&2; \
	    echo "  A silent pass here is indistinguishable from a green suite." >&2; \
	    exit 1; \
	  fi; \
	  if [ "$$n" -lt $(BENCH_TEST_MIN_TESTS) ]; then \
	    echo "[test-bench] FATAL: collected $$n tests, floor is $(BENCH_TEST_MIN_TESTS)." >&2; \
	    echo "  A rename or deletion has probably silently reduced this gate." >&2; \
	    exit 1; \
	  fi; \
	  echo "[test-bench] collected $$n tests (floor $(BENCH_TEST_MIN_TESTS))"; \
	  exit $$status

# Local mirror of the `agent_installation/tests/` suite that CI already
# runs (.github/workflows/build-test.yml, "Renderer parity
# (managed-block byte-for-byte)": `cd agent_installation && python3 -m
# unittest discover tests`).
#
# WHY THIS TARGET EXISTS
#
# That 318-case suite was reachable from CI and from nowhere else. No
# make target and no pre-commit step ran it, so the one Python suite
# the project actually treats as a merge gate could not be reproduced
# or triaged locally — and when it went red, the first person to notice
# was CI.
#
# Measured with a deliberately failing test added to a per-adapter
# suite (a file this command does not even reach): `make test` exited 0,
# `scripts/pre-commit` exited 0, and neither mentioned the sabotaged
# test. Same class of gap as the scripts/tests/ one closed by
# test-scripts: a suite with no runner is not a gate, it is a file.
#
# SAFETY
#
# The suite is read-only with respect to live state. It reads the
# operator's installed host files (`~/.claude/CLAUDE.md`,
# `~/.pi/agent/AGENTS.md`, per-host install targets) and the repository
# working tree, and degrades explicitly: snippet fallbacks for hosts
# with no globally installed file, and a per-host skip driven by an
# integration-installed probe, so a machine without a given host
# installed does not produce spurious failures. It writes nothing
# outside temp dirs. Measured cost: ~33s.
#
# SCOPE
#
# This is the umbrella for everything in agent_installation/tests/. It
# has two parts:
#
#   1. `cd agent_installation && python3 -m unittest discover tests` —
#      the CI-owned renderer-parity / managed-block byte-for-byte suite
#      that the workflow already runs on its own line for ordering.
#      That same line is the local mirror; running it here too gives a
#      single command that exercises the whole agent_installation tree.
#
#   2. The per-adapter suites under agent_installation/mpm-*/tests/
#      (executed by `make test-agent-adapters` below). These pin each
#      adapter's installer contract (markers, idempotency, scope
#      resolution, fresh/replace/append/uninstall, JS lifecycle/run-
#      time guarantees) and were previously reachable from NO other
#      runner — not from `make test`, not from `make test-race`, not
#      from CI. Folding them in here is what makes them part of the
#      validation surface: `make test`, `make test-race`, and
#      `make release-gate` all reach this target, and through it the
#      per-adapter suites. CI's separate `cd agent_installation && ...
#      discover tests` line is preserved (it tests managed-block
#      byte-for-byte parity in a controlled order and is not on this
#      umbrella's path).
#
# Depends on `build` for the same reason `test` does:
# tests/test_build_install_ownership.py asserts that $(BUILD_DIR)/mpm
# exists and is a compiled binary, so a fresh checkout fails this target
# on the very first ownership assertion without the artifacts. CI runs
# the same suite directly (`cd agent_installation && python3 -m unittest
# discover tests`) and therefore needs `make build` in the job — a make
# prerequisite cannot help a line that never invokes make.
test-agent-installation: build
	@$(MAKE) test-agent-adapters; \
	  ad_status=$$?; \
	  cd agent_installation && out=$$(python3 -m unittest discover tests 2>&1); status=$$?; \
	  printf '%s\n' "$$out"; \
	  n=$$(printf '%s\n' "$$out" | sed -n 's/^Ran \([0-9][0-9]*\) tests\?.*/\1/p' | tail -1); \
	  if [ -z "$$n" ]; then \
	    echo "[test-agent-installation] FATAL: could not parse a test count." >&2; \
	    echo "  A silent pass here is indistinguishable from a green suite." >&2; \
	    exit 1; \
	  fi; \
	  if [ "$$n" -lt $(AGENT_INSTALL_TEST_MIN_TESTS) ]; then \
	    echo "[test-agent-installation] FATAL: collected $$n tests, floor is $(AGENT_INSTALL_TEST_MIN_TESTS)." >&2; \
	    echo "  A rename or deletion has probably silently reduced this gate." >&2; \
	    exit 1; \
	  fi; \
	  echo "[test-agent-installation] collected $$n tests (floor $(AGENT_INSTALL_TEST_MIN_TESTS))"; \
	  if [ $$status -ne 0 ]; then exit $$status; fi; \
	  exit $$ad_status

# The negative-control harness for Continuity 001 PR 2.
#
# It removes one invariant from the service's SOURCE at a time and
# requires the acceptance suite to notice. The harness's exit code is
# the gate: it asks three questions of every load-bearing control — the
# named test must fail, the control must break nothing it did not
# declare it would break, and it must not have broken more than a third
# of the baseline.
#
# WHY THIS TARGET EXISTS
#
# Until this target and the matching CI step, the harness ran in NO
# CI job and in NO make target. The only invocation was the Go
# pinning test's --selftest, which returns before main() is ever
# called — so a green CI result said nothing about the harness's own
# gate, and a mutation of the gate's verdict path left every test in
# the tree green.
#
# It is deliberately NOT wired into `make test`: it MUTATES the
# working tree in place, and a gate that leaves the tree dirty when it
# is interrupted is a worse hazard than a gate that is slow. It has its
# own target, and CI runs it as its own step.
#
# The cost is one full acceptance-suite run per control: sixteen
# controls plus a baseline.
test-continuity-controls:
	@python3 scripts/continuity-001-pr2-controls.py

# Runner for the per-adapter suites under agent_installation/mpm-*/tests/.
#
# Each agent adapter ships its own installer with its own contract. The
# per-adapter suites pin that contract (markers, idempotency, scope
# resolution, fresh/replace/append/uninstall, JS lifecycle/runtime
# guarantees). This target walks every adapter listed in AGENT_ADAPTERS
# and AGENT_ADAPTERS_JS, runs its suite in isolation, counts the result,
# and propagates a non-zero exit if any suite failed or any count fell
# below the per-language floor. A missing `node` or `python3` on PATH
# is a hard error rather than a silent skip: silently skipping the JS
# or Python families on a host that cannot run them is how these suites
# became invisible to the gate stack in the first place.
#
# The JS families are invoked as `node --test 'tests/*.test.js'`, not
# `node --test tests/`. On Node 24.20 the directory form resolves
# `tests` as a MODULE and dies with MODULE_NOT_FOUND, exiting 1 with a
# plausible-looking summary and zero passes. The pass-count floor is
# what turns that into an explicit refusal instead of a number.
#
# The node test runner's default reporter is version-dependent
# (TAP on Node 18/20.x, the "spec" form on Node >= 22.6). Pin it
# to TAP with `--test-reporter=tap` so the output is stable across
# every Node minor the project supports, then strip ANSI escapes
# and match the TAP `# pass N` summary line. The previous recipe
# matched `^ℹ pass` (the spec form) and silently parsed an empty
# match against the TAP form, which is what the GitHub Actions
# ubuntu-24.04 runner emits by default — that is the failure
# that this fix closes.
#
# NOT INCLUDED (and now GONE): mpm-claude-code/tests/session_start_hook.test.sh.
# It was a host-specific live check — it exports MPM_WORKSPACE="$HOME/.mpm"
# and invokes "$HOME/.local/bin/mpm" — so it depended on this machine's
# actual install and could never join a hermetic gate. It was retired
# with the Claude Code adapter on 2026-10-27. The exclusion is still
# recorded here so the reasoning is not lost: a live check that reads
# the operator's own HOME is not a gate, it is a manual smoke test.
#
# Currently invoked by test-agent-installation (which `make test`,
# `make test-race`, and `make release-gate` already depend on). Direct
# invocation remains useful as a fast ~50s local debug surface.
test-agent-adapters:
	@command -v node >/dev/null 2>&1 || { \
	   echo "[test-agent-adapters] FATAL: node not found on PATH." >&2; \
	   echo "  The .test.js suites would be silently skipped, which is how" >&2; \
	   echo "  they became unreachable in the first place." >&2; \
	   exit 1; }; \
	 command -v python3 >/dev/null 2>&1 || { \
	   echo "[test-agent-adapters] FATAL: python3 not found on PATH." >&2; \
	   exit 1; }; \
	 py_total=0; js_total=0; ts_total=0; failed=0; \
	 for d in $(AGENT_ADAPTERS); do \
	   if [ ! -d "agent_installation/$$d/tests" ]; then \
	     echo "[test-agent-adapters] FATAL: agent_installation/$$d/tests is missing." >&2; \
	     echo "  AGENT_ADAPTERS lists it, so its absence is a packaging error." >&2; \
	     exit 1; \
	   fi; \
	   out=$$(cd "agent_installation/$$d" && python3 -m unittest discover tests 2>&1); status=$$?; \
	   printf '%s\n' "$$out"; \
	   n=$$(printf '%s\n' "$$out" | sed -n 's/^Ran \([0-9][0-9]*\) tests\?.*/\1/p' | tail -1); \
	   if [ -z "$$n" ]; then \
	     echo "[test-agent-adapters] FATAL: $$d reported no test count." >&2; \
	     exit 1; \
	   fi; \
	   py_total=$$((py_total + n)); \
	   if [ $$status -ne 0 ]; then failed=1; fi; \
	 done; \
	 if [ $$py_total -lt $(AGENT_ADAPTER_TEST_MIN_PY_TESTS) ]; then \
	   echo "[test-agent-adapters] FATAL: collected $$py_total Python tests, floor is $(AGENT_ADAPTER_TEST_MIN_PY_TESTS)." >&2; \
	   exit 1; \
	 fi; \
	 echo "[test-agent-adapters] Python: $$py_total tests (floor $(AGENT_ADAPTER_TEST_MIN_PY_TESTS))"; \
	 # The JavaScript adapter family was retired with its adapters \
	 # (2026-10-27). The empty state is EXPLICIT, not a skipped \
	 # gate: the recipe says so out loud, and it refuses to \
	 # continue if a JavaScript suite exists that is not wired in. \
	 if [ -z "$(strip $(AGENT_ADAPTERS_JS))" ]; then \
	   if [ -n "$(strip $(AGENT_ADAPTER_TEST_MIN_JS_TESTS))" ]; then \
	     echo "[test-agent-adapters] FATAL: AGENT_ADAPTERS_JS is empty but AGENT_ADAPTER_TEST_MIN_JS_TESTS is set." >&2; \
	     echo "  The retired JavaScript family has no measured population, so a floor" >&2; \
	     echo "  for it is meaningless. Remove the floor, or wire the family back in." >&2; \
	     exit 1; \
	   fi; \
	   echo "[test-agent-adapters] JS: no JavaScript adapter family remains — $(AGENT_ADAPTERS_JS_EMPTY_REASON)"; \
	   echo "[test-agent-adapters] JS: a DECLARED empty state, not a skipped gate."; \
	   js_unlisted=$$(for d in agent_installation/mpm-*/; do \
	     if [ -d "$$d" ] && ls "$$d"tests/*.test.js >/dev/null 2>&1; then echo "$$d"; fi; \
	   done); \
	   if [ -n "$$js_unlisted" ]; then \
	     echo "[test-agent-adapters] FATAL: JavaScript adapter suites exist but AGENT_ADAPTERS_JS is empty:" >&2; \
	     echo "$$js_unlisted" >&2; \
	     echo "  Wire the adapter into AGENT_ADAPTERS_JS and set" >&2; \
	     echo "  AGENT_ADAPTER_TEST_MIN_JS_TESTS to a measured pass-count floor." >&2; \
	     echo "  An unwired JavaScript suite is a silent gap in the gate." >&2; \
	     exit 1; \
	   fi; \
	 else \
	   if [ -z "$(strip $(AGENT_ADAPTER_TEST_MIN_JS_TESTS))" ]; then \
	     echo "[test-agent-adapters] FATAL: AGENT_ADAPTERS_JS is non-empty but AGENT_ADAPTER_TEST_MIN_JS_TESTS is unset." >&2; \
	     echo "  A JavaScript family with no pass-count floor is a silent gate." >&2; \
	     exit 1; \
	   fi; \
	 for d in $(AGENT_ADAPTERS_JS); do \
	   if [ ! -d "agent_installation/$$d/tests" ]; then \
	     echo "[test-agent-adapters] FATAL: agent_installation/$$d/tests is missing." >&2; \
	     exit 1; \
	   fi; \
	   # The `node --test` invocation MUST receive concrete file \
	   # paths, not a literal glob. Node 20 (the GitHub Actions \
	   # ubuntu-24.04 runner) treats a literal pattern that does \
	   # not match as "Could not find '<pattern>'" and exits 0, \
	   # which trips the empty-summary FATAL downstream. Node 26 \
	   # silently falls back to "0 tests" -- same failure mode, \
	   # different surface. The fix is to expand the glob with the \
	   # shell (portable POSIX `set -- <pattern>`) and pass the \
	   # resulting concrete filenames via "$$@". The `[ -e "$$1" ]` \
	   # guard distinguishes "glob matched something" from "glob \
	   # matched nothing" (in which case $$1 is the literal pattern \
	   # and the file-existence check fails). This mirrors the TS \
	   # branch's "build an explicit file list, fail closed on \
	   # empty" pattern (Makefile:929-937). \
	   out=$$(cd "agent_installation/$$d" && { set -- tests/*.test.js; if [ ! -e "$$1" ]; then echo "[test-agent-adapters] FATAL: $$d has no .test.js files under tests/." >&2; echo "  AGENT_ADAPTERS_JS lists $$d, so its absence is a packaging error." >&2; exit 1; fi; node --test --test-reporter=tap "$$@" 2>&1; }); status=$$?; \
	   printf '%s\n' "$$out"; \
	   # node --test prints the TAP summary line as `# pass N`, \
	   # optionally wrapped in SGR color codes (e.g. \
	   # `\\e[32m# pass 117\\e[39m`). The previous parser regex \
	   # `^ℹ pass` matched only the "spec" form (Node >= 22.6) and \
	   # silently parsed an empty match against the TAP form \
	   # (Node 18/20.x and `--test-reporter=tap`), which is what \
	   # the GitHub Actions ubuntu-24.04 runner emits. The current \
	   # runner pins the reporter to TAP with `--test-reporter=tap` \
	   # (so the output is stable across Node 18/20/22/24/26) AND \
	   # strips ANSI escapes before extracting `# pass N`. \
	   # The escape byte is injected through a shell variable \
	   # (ESC=$(printf '\033')) rather than a literal `\x1b` in \
	   # the sed pattern.  Two reasons: (1) GNU Make preserves \
	   # `\\` literally in recipes, so writing `\\x1b` in the \
	   # source would pass `\\x1b` to sed and sed would treat \
	   # `\\` as a literal backslash, matching the text `\x1b` \
	   # instead of the ESC byte.  (2) Make's default recipe \
	   # shell is /bin/sh, which on Debian-derived systems is \
	   # dash and does NOT support bash's ANSI-C quoting ($...). \
	   # A shell variable set before the pipeline lives in the \
	   # parent shell, and its value is the actual ESC byte \
	   # regardless of which shell runs the recipe. \
	   ESC=$$(printf '\033'); \
	   n=$$(printf '%s\n' "$$out" | sed -E "s/$${ESC}\\[[0-9;]*m//g" \
	        | sed -nE 's/^# pass ([0-9][0-9]*).*/\1/p' | tail -1); \
	   if [ -z "$$n" ]; then \
	     echo "[test-agent-adapters] FATAL: $$d reported no passing-test count." >&2; \
	     echo "  node --test exited 0 without a pass line — refusing to count it." >&2; \
	     exit 1; \
	   fi; \
	   js_total=$$((js_total + n)); \
	   if [ $$status -ne 0 ]; then failed=1; fi; \
	 done; \
	 if [ $$js_total -lt $(AGENT_ADAPTER_TEST_MIN_JS_TESTS) ]; then \
	   echo "[test-agent-adapters] FATAL: collected $$js_total JS passing tests, floor is $(AGENT_ADAPTER_TEST_MIN_JS_TESTS)." >&2; \
	   exit 1; \
	   fi; \
	 echo "[test-agent-adapters] JS: $$js_total passing tests (floor $(AGENT_ADAPTER_TEST_MIN_JS_TESTS))"; \
	 fi; \
	 # TypeScript-compiled JS suite gate. Every entry in \
	 # AGENT_ADAPTERS_TS ships a `tsconfig.tests.json` and a `tests/` \
	 # tree of `.test.ts` files. The local pin for the compiler is \
	 # `node_modules/.bin/tsc` (the artifact of `npm ci` on the \
	 # adapter's own devDependencies). We DO NOT depend on a globally \
	 # installed TypeScript and DO NOT trigger an unpinned download \
	 # at gate time — a missing local binary is a hard refusal below. \
	 # The output of compilation is `--outDir`-controlled; we sort \
	 # the resulting set deterministically and run `node --test \
	 # --test-reporter=tap` against it the same way the JS branch \
	 # above does. Each adapter's tsconfig is local, so a new entry \
	 # added to AGENT_ADAPTERS_TS must ship a matching tsconfig. \
	 # Bootstrap: on a fresh checkout `agent_installation/mpm-opencode/\
	 # node_modules/` is absent; the FATAL below names the canonical \
	 # `npm ci` step. The same step populates the dev-time payload the \
	 # installer (`install.sh` Step 1) and the runtime (`install.sh` \
	 # Steps 1-3) both rely on, so the gate's local-pin requirement \
	 # matches the rest of the project's. \
	 for d in $(AGENT_ADAPTERS_TS); do \
	   if [ ! -d "agent_installation/$$d/tests" ]; then \
	     echo "[test-agent-adapters] FATAL: agent_installation/$$d/tests is missing." >&2; \
	     echo "  AGENT_ADAPTERS_TS lists it, so its absence is a packaging error." >&2; \
	     exit 1; \
	   fi; \
	   if [ ! -f "agent_installation/$$d/tsconfig.tests.json" ]; then \
	     echo "[test-agent-adapters] FATAL: agent_installation/$$d/tsconfig.tests.json is missing." >&2; \
	     echo "  AGENT_ADAPTERS_TS lists $$d, but the per-adapter compile config is not provided." >&2; \
	     exit 1; \
	   fi; \
	   tsc=$$(cd "agent_installation/$$d" && pwd -P)/node_modules/.bin/tsc; \
	   if [ ! -x "$$tsc" ]; then \
	     echo "[test-agent-adapters] FATAL: $$d has no local TypeScript compiler at node_modules/.bin/tsc." >&2; \
	     echo "  Run 'npm ci' inside agent_installation/$$d to populate devDependencies." >&2; \
	     echo "  The gate deliberately does not fall back to a global tsc: a globally" >&2; \
	     echo "  installed compiler version is unpinned here and would couple the" >&2; \
	     echo "  output to whatever the host happens to ship." >&2; \
	     exit 1; \
	   fi; \
	   printf '[test-agent-adapters] %s: compiling TypeScript tests via local tsc...\n' "$$d" >&2; \
	   if ! (cd "agent_installation/$$d" && "$$tsc" -p tsconfig.tests.json 2>&1); then \
	     echo "[test-agent-adapters] FATAL: $$d TypeScript compile failed." >&2; \
	     exit 1; \
	   fi; \
	   # The adapter's OWN PAYLOAD (dist/) is built HERE, once, before \
	   # any test file runs. It used to be built by the test files \
	   # themselves — two of them, each running a full `tsc` build \
	   # into the SAME dist/ directory — while `node --test` runs \
	   # test files in PARALLEL processes. Two compilers writing one \
	   # output directory is a data race, and the failure it produces \
	   # is silent and misleading: a reader that catches a file \
	   # mid-rewrite (tsc truncates before it writes) sees a VALID \
	   # module with no exports, which surfaces as \
	   #   "The requested module './event-envelope.js' does not \
	   #    provide an export named 'ADAPTER_SOURCE'" \
	   # — an error that names a TypeScript symbol rather than the \
	   # race that caused it. The build belongs to the gate, which \
	   # owns the order; the tests only READ dist/. \
	   printf '[test-agent-adapters] %s: building the adapter payload (dist/) via local tsc...\n' "$$d" >&2; \
	   if ! (cd "agent_installation/$$d" && "$$tsc" -p tsconfig.json 2>&1); then \
	     echo "[test-agent-adapters] FATAL: $$d adapter payload compile failed." >&2; \
	     exit 1; \
	   fi; \
	   if [ ! -d "agent_installation/$$d/dist" ] || [ -z "$$(ls -A "agent_installation/$$d/dist" 2>/dev/null)" ]; then \
	     echo "[test-agent-adapters] FATAL: $$d compiled no adapter payload into dist/." >&2; \
	     echo "  The TS suite imports the compiled adapter modules from dist/." >&2; \
	     echo "  An empty dist/ would make every one of those imports fail." >&2; \
	     exit 1; \
	   fi; \
	   js_files=$$(cd "agent_installation/$$d" && ls tests-build/*.test.js 2>/dev/null | sort); \
	   if [ -z "$$js_files" ]; then \
	     echo "[test-agent-adapters] FATAL: $$d compiled no .test.js files under tests-build/." >&2; \
	     echo "  The compile did not produce any runnable output (regression class: TS suite" >&2; \
	     echo "  collects zero tests and is silently accepted as a green gate)." >&2; \
	     exit 1; \
	   fi; \
	   js_glob=$$(printf '%s\n' "$$js_files" | tr '\n' ' '); \
	   out=$$(cd "agent_installation/$$d" && node --test --test-reporter=tap $$js_glob 2>&1); status=$$?; \
	   printf '%s\n' "$$out"; \
	   ESC=$$(printf '\033'); \
	   n=$$(printf '%s\n' "$$out" | sed -E "s/$${ESC}\\[[0-9;]*m//g" \
	        | sed -nE 's/^# pass ([0-9][0-9]*).*/\1/p' | tail -1); \
	   if [ -z "$$n" ]; then \
	     echo "[test-agent-adapters] FATAL: $$d reported no passing-test count." >&2; \
	     echo "  node --test exited 0 without a pass line — refusing to count it." >&2; \
	     exit 1; \
	   fi; \
	   ts_total=$$((ts_total + n)); \
	   if [ $$status -ne 0 ]; then failed=1; fi; \
	 done; \
	 if [ $$ts_total -lt $(AGENT_ADAPTER_TEST_MIN_TS_TESTS) ]; then \
	   echo "[test-agent-adapters] FATAL: collected $$ts_total TS passing tests, floor is $(AGENT_ADAPTER_TEST_MIN_TS_TESTS)." >&2; \
	   exit 1; \
	 fi; \
	 echo "[test-agent-adapters] TS: $$ts_total passing tests (floor $(AGENT_ADAPTER_TEST_MIN_TS_TESTS))"; \
	 if [ $$failed -ne 0 ]; then \
	   echo "[test-agent-adapters] KNOWN FAILURES PRESENT — this target is not a gate." >&2; \
	   echo "  See the counts in this target's Makefile comment. Fix them" >&2; \
	   echo "  individually before considering gating it." >&2; \
	   exit 1; \
	 fi; \
	 echo "[test-agent-adapters] all adapter suites green"

# Release acceptance suite — cross-agent continuity, public-CLI parity,
# supersession trace, scale/e2e boundary tests. Spins up real subprocess
# invocations of the `$(BUILD_DIR)/mpm` artifact so it requires
# `make build` first; the FTS5
# build flags must match the production binary or the schema-migration
# path leaves lessons_fts (and other FTS5 modules) unbuilt, surfacing
# as "no such table: main.<base>_fts" at INSERT time on the lessons
# view. This target was previously omitted from `make test` because it
# is slower (subprocess overhead per case) and has a build-artifact
# dependency; promoted to a dedicated target so the regression class
# above cannot recur silently. Run pre-release.
#
# OWNERSHIP. `release_acceptance` is a separate Go module (its own
# go.mod), so `./...` from the root cannot descend into it. The
# canonical "is this release shippable?" gate is `make release-gate`
# below, which composes `test-race` and `test-release`. CI runs both
# in its own job so a green PR cannot mask release-only regressions
# — see .github/workflows/build-test.yml for the `release-gate` job.
#
# NON-VACUITY GUARD. Same failure shape as SCRIPTS_TEST_MIN_TESTS:
# `go test -list <regex>` exits 0 when nothing matches, so a renamed
# test or a moved package would turn `release-gate` into a silent
# pass. The recipe counts via `go test -list` first and fails on an
# unparseable, zero, or below-floor count BEFORE running the suite.
# The list output is discarded so the test run itself stays silent.
#
# RUN forwards to the release_acceptance package; default is all tests.
test-release: build
	@mod=release_acceptance; \
	  n=$$(cd $$mod && CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -tags fts5 -list '.*' ./... 2>/dev/null | grep -cE '^Test' || true); \
	  if [ -z "$$n" ] || [ "$$n" -eq 0 ]; then \
	    echo "[test-release] FATAL: collected 0 tests, floor is $(RELEASE_TEST_MIN_TESTS)." >&2; \
	    echo "  \`go test -list\` matched nothing — the release_acceptance module is empty" >&2; \
	    echo "  or the regex is wrong. A silent pass here is indistinguishable from a green suite." >&2; \
	    exit 1; \
	  fi; \
	  if [ "$$n" -lt $(RELEASE_TEST_MIN_TESTS) ]; then \
	    echo "[test-release] FATAL: collected $$n tests, floor is $(RELEASE_TEST_MIN_TESTS)." >&2; \
	    echo "  A rename or deletion has probably silently reduced this gate." >&2; \
	    exit 1; \
	  fi; \
	  echo "[test-release] collected $$n tests (floor $(RELEASE_TEST_MIN_TESTS))"; \
	  cd $$mod && CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -count=1 -v -tags fts5 $(RELEASE_RUN) ./...

# Non-short host-identity acceptance gate for restricted remote Bash. This
# runs the real privileged helper service (via root or passwordless sudo),
# real nested bubblewrap and the real host-kernel dedicated identity, proving
# identity, host-observed file ownership, refusal, active disable with
# descendant termination, and private history/redaction. Missing
# prerequisites FAIL rather than skip so a CI job cannot pass on skips.
test-release-remote-bash: build
	@echo "[test-release-remote-bash] non-short host-identity acceptance"
	cd release_acceptance && MPM_RELEASE_ACCEPTANCE_REQUIRE_HOST_HELPER=1 CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -count=1 -v -short=false -tags fts5 -run '^TestGatewayRemoteBash' ./...

# Aggregate release gate. Composes the broad race-detector suite with
# the cross-agent continuity / public-CLI subprocess suite. Both leaves
# depend on `build` so $(BUILD_DIR)/mpm is available to the subprocess
# test cases that shell out to it; that dependency used to live only on
# test-release, on the reasoning that test-race was the inner dev-loop
# gate and should stay build-free. A no-op rebuild is 0.35s, so that
# reasoning cost a broken fresh-clone pre-merge gate for nothing.
# Release_acceptance cannot silently fall outside future release
# validation while this aggregate exists.
#
# Re-anchoring note (2026-10-15): an earlier cut of this comment
# promoted the more conservative `release-gate: build test-release`
# shape on the grounds that the `gate` job already covers the race
# detector and `make test-scripts`, so depending on `test-race` here
# would re-run them inside the release-gate job. That argument
# overrides a deliberate contract: `scripts/tests/`
# `test_makefile_agent_adapter_wiring.TestGateReachability` (added
# in 467d520, alongside the rest of the #14 wiring) pins
# `release-gate` as a comprehensive sweep that reaches
# `test-agent-installation` and `test-agent-adapters`. Pinning a
# contract is itself the proof that the work is intentional, not
# accidental duplication, so the right correction is to keep the
# reach the test demands and accept the extra `test-scripts`
# invocation per CI run as the cost of the explicit design.
release-gate: test-race test-release test-release-remote-bash

# Run tests with the race detector enabled.
# Mirrors `make test` but adds `-race`. Depends on `build` for the same
# reason `test` does — the cmd/mpm subprocess tests need $(BUILD_DIR)/mpm,
# and the race gate is worthless if it cannot run on a fresh clone.
# Both flags are required:
#   * `-race`                   — race detector for goroutine/data races
#   * `CGO_CFLAGS=...FTS5`      — C-level compile flag enabling FTS5 in SQLite
#   * `-tags fts5`              — Go build tag selecting the FTS5 driver path
# Bare `go test -race ./...` (no flags) compiles go-sqlite3 without FTS5 and
# breaks the search, pointer-resolution, and scheduler-triggers code paths
# that unconditionally assume FTS5 is compiled in. Both flags are part of
# the substrate's mandatory FTS5 integrity guarantee — see CLAUDE.md §3.
#
# The internal/core pack carries its own CORE_RACE_TEST_TIMEOUT budget
# explicitly, because it is the other large pack in this target and Go's
# DEFAULT 10-minute timeout is shorter than that budget (and 20m proved
# too tight under CI runner variance — see CORE_RACE_TEST_TIMEOUT). Without
# it, the pack dies on a loaded CI runner (which is ~1.5x slower than a
# developer host) with "panic: test timed out after 10m0s" — a
# timeout, not a test failure, and one that takes the whole pack's
# results with it. The other packs in this target are small enough to
# finish inside Go's default.
test-race: build
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -race -tags fts5 -timeout $(CMD_TEST_TIMEOUT) -v ./cmd/...
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -race -tags fts5 -v ./internal/telemetry/...
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -race -tags fts5 -v ./internal/buildinfo/...
	cd internal/core && CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -race -tags fts5 -timeout $(CORE_RACE_TEST_TIMEOUT) -v ./...
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -race -tags fts5 -v ./internal/scheduler/...
	CGO_CFLAGS=$(CGO_CFLAGS) CGO_LDFLAGS=$(CGO_LDFLAGS) $(GO) test -race -tags fts5 -v ./internal/critic/...
	$(MAKE) test-testenv-race
	$(MAKE) test-tools-race
	$(MAKE) test-scripts
	$(MAKE) test-bench
	$(MAKE) test-agent-installation
	$(MAKE) test-gateway-race

# Run golangci-lint (advisory only — does not gate CI).
# Install: go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest
lint:
	@command -v golangci-lint >/dev/null 2>&1 || { echo "golangci-lint not installed. Run: go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest"; exit 1; }
	golangci-lint run ./...

# Clean DEVELOPER build artifacts. Also removes stray root-level binaries: a
# bare `go build ./cmd/mpm` (without -o $(BUILD_DIR)/ and without the FTS5
# flags) drops a non-canonical, non-FTS5 `mpm` at the repo root that shadows
# nothing but confuses everything.
#
# THIS TARGET MUST NEVER TOUCH $(PREFIX). While BUILD_DIR was the relative
# path `bin`, `clean` run from the canonical checkout executed
# `rm -rf ~/.mpm/bin` — deleting all five live binaries, including the one
# systemd was executing. `clean` now removes only $(BUILD_DIR), and
# `assert-build-dir-safe` re-checks the resolved path first so a future edit
# cannot silently widen its blast radius.
#
# It also does NOT remove the checkout's own `bin/` directory if one exists
# from before this separation; that directory is no longer owned by any
# target. Delete it by hand if you have one.
clean: assert-build-dir-safe
	rm -rf $(BUILD_DIR)
	rm -f ./mpm ./mpm-critic ./mpm-scheduler ./mpm-mcp ./mpm-telemetry
	@echo "🧹 Cleaned $(BUILD_DIR)/ (plus stray root binaries). \$$(PREFIX)/bin/ untouched."

# Refresh all currently supported locally-installed MPM agent-integration
# artifacts from the canonical repository sources. Safe to re-run (each
# adapter's installer preserves user-authored content outside the managed
# block). Fails clearly if an adapter cannot be refreshed.
#
# This target is host-agnostic: it does not name any specific adapter.
# The reconciliation entry point discovers every adapter under
# agent_installation/mpm-* that contributes a `reconcile.json` manifest
# and invokes its installer. Opt-in adapters (those whose managed block
# is intentionally absent on this machine) ship with `opt_in: true` so
# the generic pass leaves them alone.
#
# Per-adapter behavior is declared in each adapter's `reconcile.json`.
# Installers are idempotent; on a no-op they print a confirmation and
# exit 0. After refresh, `make check-installed` and `make
# check-installed-drift` verify byte-parity.
AGENT_INSTALL_DIR := agent_installation
refresh-installed:
	@echo "==> refreshing host installed artifacts from canonical source..."
	@echo ""
	@echo "    [1/N] regenerating host template snippets from canonical source"
	@cd $(AGENT_INSTALL_DIR) && python3 scripts/render_managed_blocks.py || { echo "    FAIL: render_managed_blocks.py failed" >&2; exit 2; }
	@echo ""
	@echo "    [2/N] reconciling installed managed blocks via the host-agnostic entry point"
	@MPM_BUILD_VERSION="$(MPM_BUILD_VERSION)" MPM_BUILD_COMMIT="$(MPM_BUILD_COMMIT)" \
	    python3 $(AGENT_INSTALL_DIR)/scripts/reconcile_managed_blocks.py --home $(HOME) || { echo "    FAIL: reconcile_managed_blocks.py failed" >&2; exit 3; }
	@echo ""
	@cd $(AGENT_INSTALL_DIR) && python3 scripts/render_managed_blocks.py --check \
	    && echo "==> refresh complete; render check PASS." \
	    || { echo "    FAIL: post-refresh render --check failed (drift between canonical source and installed artifacts)" >&2; exit 4; }

# Verify that every persistent-file host's installed managed block
# byte-matches the canonical render. Closes the gap exposed on
# 2026-09-28 when the Pi, Claude, and OpenCode managed blocks
# remained on the 2026-09-04 7-section contract three weeks after
# the 2026-09-27 1.0.0 -> 1.2.0 expansion: the render script's
# `--check` mode validated the snippet, but no check validated the
# next hop in the chain (snippet -> installed persistent file).
#
# This is an OPERATIONAL check against this machine's live install, and
# is deliberately NOT part of `make test`. A source gate that fails
# whenever the installed instructions predate the source cannot be
# passed by a correct source change and cannot be trusted to mean "the
# source is broken" when it does fail — so canonical `make test` and
# `make test-race` validate the source tree only (including hermetic
# coverage of this same detection logic against a synthetic install
# tree). This target opts in to the machine-specific scope.
#
# `make refresh-installed` is the canonical repair path. This
# target is read-only (does not modify the install targets); on
# failure it prints the per-host drift, first divergent line, and
# the repair command.
check-installed-drift:
	@cd $(AGENT_INSTALL_DIR) && MPM_CHECK_INSTALLED_DRIFT=1 python3 -m unittest tests.test_installed_block_drift -v \
	    || { echo "    FAIL: installed managed blocks drifted from canonical render; run \`make refresh-installed\` to repair" >&2; exit 1; }

# Read-only diagnostic for installed managed blocks. Distinguishes
# PASS / WARN / ABSENT / ERROR per host, with the canonical repair
# path printed for each non-PASS verdict. Exit code is 0 when all
# installed hosts are PASS, 1 when any WARN or ERROR is observed.
# This is the operational diagnostic complement to
# check-installed-drift (which only fails on drift and does not
# report presence separately).
check-installed:
	@python3 $(AGENT_INSTALL_DIR)/scripts/check_installed_managed_blocks.py

# ---------------------------------------------------------------------------
# Documentation freshness gate
# ---------------------------------------------------------------------------
# Answers one question: does the documentation still agree with the
# repository?
#
# Hard-fails ONLY on objective, mechanically demonstrated defects:
#
#   links                relative Markdown links that resolve to nothing
#   anchors              `#fragment` targets that do not exist
#   missing-paths        backticked repo paths that no longer exist
#   tool-names           `mpm call <tool>` naming a tool not in the registry
#   tool-actions         `<tool> action=<verb>` outside the registered enum
#   make-targets         `make <target>` naming a target the Makefile lacks
#   build-paths          `bin/mpm` where the real path is .build/bin or ~/.mpm/bin
#   managed-block        rendered managed block drifted from canonical source
#   library-status       a docs/library/ entry with no status label or no index row
#   retired-adapter-paths  a path into a retired adapter directory
#
# Reports WITHOUT failing:
#
#   retired-host-mentions  brand mentions in the documents that speak for today
#   stale-status           "awaiting approval" / "pending implementation" etc.
#   docs-impact            a contract-bearing code change with no doc change
#
# The split is deliberate. A gate that fails on judgement calls gets switched
# off, and a switched-off gate protects nothing.
#
# The gate reads files and `git diff`/`git log` only. It never opens a
# database, reads MPM state, contacts a service or uses credentials, so it is
# safe to run on a clean checkout and in CI.
#
# DOCS_CHECK_BASE selects the ref the docs-impact review diffs against. In CI
# it is set to the pull request's base SHA; locally it falls back to
# origin/main.
#
# See docs/DOCUMENTATION-MAP.md for which document owns which fact, and why
# each row of the dependency map exists.
DOCS_CHECK_BASE ?= origin/main

docs-check:
	@python3 scripts/docs_check --base "$(DOCS_CHECK_BASE)"

# The gate's own tests. These are also reached by `make test-scripts`
# (scripts/tests/ is discovered wholesale), so this target exists for the
# fast local loop rather than for CI.
test-docs-check:
	@cd scripts && python3 -m unittest tests.test_docs_check

# Show help
help:
	@echo "mpm Makefile"
	@echo ""
	@echo "  Build output: \$(BUILD_DIR) relative to this checkout (scratch; never installed)"
	@echo "  Install root: \$$(PREFIX)/bin/ = \$$HOME/.mpm/bin/ (no sudo, no /usr/local copy)"
	@echo "               THIS IS WHAT THE RUNNING SERVICES EXECUTE."
	@echo ""
	@echo "  Targets:"
	@echo "    make build               - Build all five binaries to \$(BUILD_DIR)/ (mpm, mpm-mcp,"
	@echo "                              mpm-scheduler, mpm-critic, mpm-telemetry)"
	@echo "    make install             - DEPLOY \$(BUILD_DIR)/ to \$$(PREFIX)/bin/ (default \$$HOME/.mpm)"
	@echo "    make service-scheduler   - Install mpm-scheduler systemd user unit"
	@echo "    make service             - Alias for service-scheduler"
	@echo "    make uninstall-service   - Remove the installed systemd user unit"
	@echo "    make gen-cli             - Regenerate the CLI catalogue in docs/SPEC.md §8"
	@echo "    make test                - THE test entry point. Builds first, then runs the full"
	@echo "                              suite (root + internal/core + scheduler + critic + tools +"
	@echo "                              scripts + agent_installation). Correct on a fresh clone:"
	@echo "                              clone, then 'make test'. No separate build step needed."
	@echo "    make test-race           - Same, under -race (the pre-merge gate)"
	@echo "    make test-tools          - Run the full internal/core/tools module"
	@echo "    make test-tools-precommit- Run the tools guard subset the pre-commit hook uses"
	@echo "    make install-hooks       - Install scripts/pre-commit into .git/hooks (no network)"
	@echo "    make lint                - Run golangci-lint (advisory; not CI-gated)"
	@echo "    make clean               - Remove \$(BUILD_DIR)/ (never touches \$$(PREFIX)/bin/)"
	@echo "    make help                - Show this help"
	@echo ""
	@echo "  Version: $(VERSION)"
	@echo "  Prefix:   $(PREFIX)"
# One-off MH-001B administrative utility. Built explicitly by
# `make build-cohort`; never included in the installed runtime payload.
.PHONY: build-cohort
build-cohort:
	CGO_CFLAGS=-DSQLITE_ENABLE_FTS5=1 CGO_LDFLAGS=-lm go build -tags fts5 $(BUILD_LDFLAGS) \
    -ldflags "$(shell $(BUILD_PROVENANCE) ldflags) -X github.com/flowbyte-com/mpm/internal/cohort0031.SourceTree=$$(git rev-parse HEAD^{tree}) -X github.com/flowbyte-com/mpm/internal/cohort0031.SourceDirty=$$(test -z "$$(git status --porcelain)" && echo clean || echo dirty)" \
    -o .build/bin/mpm-cohort-0031 ./cmd/mpm-cohort-0031
