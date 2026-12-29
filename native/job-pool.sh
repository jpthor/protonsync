#!/bin/bash
# Background job pool with bounded concurrency and collected failure logs.
# Source this file; do not execute it.

job_max=${PROTONSYNC_BUILD_JOBS:-$(nproc)}
[[ $job_max =~ ^[1-9][0-9]*$ ]] || job_max=1
# Blood sanitizer and release builds already use multiple cores. Cap the pool
# at 2 so concurrent suites do not oversubscribe a 4-core builder.
if [[ -z ${PROTONSYNC_BUILD_JOBS:-} && $job_max -gt 2 ]]; then
    job_max=2
fi
job_log_dir=${job_log_dir:-$(mktemp -d "${TMPDIR:-/tmp}/protonsync-jobs.XXXXXXXX")}
declare -A job_name_by_pid=()
declare -A job_log_by_pid=()
job_failed=0
job_last_pid=

job_reap() {
    local pid=$1 status=$2
    local name=${job_name_by_pid[$pid]-} log=${job_log_by_pid[$pid]-}
    [[ -n $name ]] || return 0
    unset "job_name_by_pid[$pid]"
    unset "job_log_by_pid[$pid]"
    if (( status == 0 )); then
        printf 'ok %s\n' "$name"
        if [[ -s $log ]]; then
            cat "$log"
        fi
    else
        printf 'FAIL %s (exit %s)\n' "$name" "$status" >&2
        cat "$log" >&2 || true
        job_failed=1
    fi
}

job_wait_pid() {
    local pid=$1 status
    if wait "$pid"; then
        status=0
    else
        status=$?
    fi
    job_reap "$pid" "$status"
}

job_wait_one() {
    local pid=0 status
    if (( ${#job_name_by_pid[@]} == 0 )); then
        return 0
    fi
    if wait -n -p pid; then
        status=0
    else
        status=$?
    fi
    if (( pid > 0 )); then
        job_reap "$pid" "$status"
    fi
}

job_wait_slot() {
    while (( ${#job_name_by_pid[@]} >= job_max )); do
        job_wait_one
    done
}

start_job() {
    local name=$1
    shift
    job_wait_slot
    if (( job_failed )); then
        return 0
    fi
    local log="$job_log_dir/${name}.log"
    (
        set -euo pipefail
        printf 'start %s\n' "$name"
        "$@"
        printf 'done %s\n' "$name"
    ) >"$log" 2>&1 &
    local pid=$!
    job_name_by_pid[$pid]=$name
    job_log_by_pid[$pid]=$log
    job_last_pid=$pid
}

wait_pids() {
    local pid
    for pid in "$@"; do
        if [[ -n ${job_name_by_pid[$pid]+set} ]]; then
            job_wait_pid "$pid"
        fi
    done
    (( job_failed == 0 ))
}

wait_jobs() {
    local pid status
    local pids=()
    while (( ${#job_name_by_pid[@]} > 0 )); do
        pids=("${!job_name_by_pid[@]}")
        for pid in "${pids[@]}"; do
            if wait "$pid"; then
                status=0
            else
                status=$?
            fi
            job_reap "$pid" "$status"
        done
    done
    (( job_failed == 0 ))
}
