#!/bin/bash
# shellcheck disable=SC2086,SC2016,SC2034,SC2001 # mktemp paths have no spaces; check() evals its quoted conditions, which use t0
# End-to-end check of zoomies-tart-launcher against the stub tart.
# Usage: contrib/tart/test/launcher-e2e.sh contrib/tart/zoomies-tart-launcher contrib/tart/test/stub-tart (macOS, bash 4+)
set -uo pipefail
L=$1; STUB=$2
T=$(mktemp -d); export STUB_ROOT=$T; mkdir -p $T/vms
printf 'TART_HOME=%s\nZOOMIES_TART_BIN=%s\nZOOMIES_TART_BASE=base\nZOOMIES_TART_MAX_VMS=2\nZOOMIES_TART_GUEST_ENV=%s\nZOOMIES_TART_BOOT_TIMEOUT=20\nZOOMIES_TART_LOCK=%s/lock\n' "$T" "$STUB" "$T/guest.env" "$T" > $T/conf
printf 'FLOWDECK_LICENSE_KEY=secret-abc123\n' > $T/guest.env; chmod 600 $T/guest.env
R=$T/runners/zoomies-agent-pager-mac-desktop-borg-cube-04-tart-ab12; mkdir -p $R/bin
cat > $R/bin/Runner.Listener <<'L'
#!/bin/bash
echo "listener args: $*"
echo "jit=${ACTIONS_RUNNER_INPUT_JITCONFIG:-missing}"
echo "cwd=$PWD"
"$ACTIONS_RUNNER_HOOK_JOB_STARTED" | tee "$STUB_ROOT/hook.out"
[ "${1:-}" = run ] && exit 3
L
chmod +x $R/bin/Runner.Listener
fail=0; check(){ if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }
out=$(env -i STUB_ROOT=$T PATH=/usr/bin:/bin HOME=$R ZOOMIES_TART_CONFIG=$T/conf ACTIONS_RUNNER_INPUT_JITCONFIG=JITVALUE "$L" run "$R" "$R/bin/Runner.Listener" run 2>&1); code=$?
echo "$out" | sed 's/^/    | /'
check "exit code passes through (3)" '[ $code = 3 ]'
check "JIT reached the guest listener" 'grep -q "jit=JITVALUE" <<<"$out"'
check "listener ran from the guest copy" 'grep -q "cwd=$T/vms/zoomies-zoomies-agent-pager-mac-desktop-borg-cube-04-tart-ab12/home/actions-runner" <<<"$out"'
check "the hook masks the guest env value in the job" 'grep -q "::add-mask::secret-abc123" $T/hook.out'
check "the mask line stays out of the host runner log" '! grep -q secret-abc123 <<<"$out"'
check "JIT never on a tart command line" '! grep -q JITVALUE $T/calls.log'
check "guest secret never on a tart command line" '! grep -q secret-abc123 $T/calls.log'
check "VM deleted after the job" '[ ! -d $T/vms/zoomies-zoomies-agent-pager-mac-desktop-borg-cube-04-tart-ab12 ]'
# cleanup of a VM left by a killed launcher
mkdir -p $T/vms/zoomies-zoomies-agent-pager-mac-desktop-borg-cube-04-tart-ab12
env -i STUB_ROOT=$T PATH=/usr/bin:/bin ZOOMIES_TART_CONFIG=$T/conf "$L" cleanup "$R" >/dev/null 2>&1; check "cleanup deletes a leftover VM" '[ ! -d $T/vms/zoomies-zoomies-agent-pager-mac-desktop-borg-cube-04-tart-ab12 ]'
env -i STUB_ROOT=$T PATH=/usr/bin:/bin ZOOMIES_TART_CONFIG=$T/conf "$L" cleanup "$R" >/dev/null 2>&1; check "cleanup of nothing succeeds" '[ $? = 0 ]'
# licence cap
mkdir -p $T/vms/a $T/vms/b
env -i STUB_ROOT=$T PATH=/usr/bin:/bin HOME=$R ZOOMIES_TART_CONFIG=$T/conf ACTIONS_RUNNER_INPUT_JITCONFIG=J "$L" run "$R" "$R/bin/Runner.Listener" run >/dev/null 2>&1; code=$?
check "third VM refused (75)" '[ $code = 75 ]'
rm -rf $T/vms/a $T/vms/b
# a limit above the licence's two is refused
sed 's/^ZOOMIES_TART_MAX_VMS=2$/ZOOMIES_TART_MAX_VMS=3/' $T/conf > $T/conf3
env -i STUB_ROOT=$T PATH=/usr/bin:/bin HOME=$R ZOOMIES_TART_CONFIG=$T/conf3 ACTIONS_RUNNER_INPUT_JITCONFIG=J "$L" run "$R" "$R/bin/Runner.Listener" run >/dev/null 2>&1; code=$?
check "a limit above two refused (2)" '[ $code = 2 ]'
check "the lock is released after a refusal" '[ ! -e $T/lock ]'
# loose guest env perms
chmod 644 $T/guest.env
env -i STUB_ROOT=$T PATH=/usr/bin:/bin HOME=$R ZOOMIES_TART_CONFIG=$T/conf ACTIONS_RUNNER_INPUT_JITCONFIG=J "$L" run "$R" "$R/bin/Runner.Listener" run >/dev/null 2>&1; code=$?
check "world-readable guest env refused (2)" '[ $code = 2 ]'
# SIGTERM mid-job deletes the VM
chmod 600 $T/guest.env
cat > $R/bin/Runner.Listener <<'L'
#!/bin/bash
echo started; sleep 60
L
perl -e 'setpgrp(0,0); exec @ARGV' env -i STUB_ROOT=$T PATH=/usr/bin:/bin HOME=$R ZOOMIES_TART_CONFIG=$T/conf ACTIONS_RUNNER_INPUT_JITCONFIG=J "$L" run "$R" "$R/bin/Runner.Listener" run > $T/term.out 2>&1 & lp=$!
for _ in $(seq 50); do grep -q started $T/term.out 2>/dev/null && break; sleep 0.2; done
kill -TERM -- -$lp; wait $lp; code=$?
sleep 1
check "SIGTERM: VM deleted" '[ ! -d $T/vms/zoomies-zoomies-agent-pager-mac-desktop-borg-cube-04-tart-ab12 ]'
echo "term exit=$code"
# SIGTERM to the launcher alone (not its group) mid-job: the VM goes at once, not when the job ends
rm -f $T/term.out
perl -e 'setpgrp(0,0); exec @ARGV' env -i STUB_ROOT=$T PATH=/usr/bin:/bin HOME=$R ZOOMIES_TART_CONFIG=$T/conf ACTIONS_RUNNER_INPUT_JITCONFIG=J "$L" run "$R" "$R/bin/Runner.Listener" run > $T/term.out 2>&1 & lp=$!
for _ in $(seq 50); do grep -q started $T/term.out 2>/dev/null && break; sleep 0.2; done
t0=$SECONDS; kill -TERM $lp; wait $lp; code=$?
check "SIGTERM to the launcher alone: it exits within 10s" '[ $((SECONDS - t0)) -lt 10 ]'
check "SIGTERM to the launcher alone: exit 143" '[ $code = 143 ]'
check "SIGTERM to the launcher alone: VM deleted" '[ ! -d $T/vms/zoomies-zoomies-agent-pager-mac-desktop-borg-cube-04-tart-ab12 ]'
pkill -f "$T/vms" 2>/dev/null || true
rm -rf "$T"; exit $fail
