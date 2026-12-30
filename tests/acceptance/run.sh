# Sourced by afr. Each profile is a separate suite() subshell and Compose project.
acceptance() {
    local profile
    command -v python3 >/dev/null || fail "Acceptance requires Python 3.10+"
    python3 -c 'import sys; sys.exit(sys.version_info < (3,10))' || fail "Python 3.10+ required"
    git rev-parse --verify HEAD >/dev/null || fail "Use a Git checkout"
    mkdir -p "$root/test-results"
    [[ ! -L "$root/test-results" ]] || fail "Refusing symlinked results"
    results=$(mktemp -d "$root/test-results/acceptance.XXXXXXXXXX")
    printf '\n=== acceptance | %s | %s ===\n' "$(git rev-parse HEAD)" "$results"
    {
        git rev-parse HEAD
        git --version
        python3 --version
        printf 'Bash %s\n' "$BASH_VERSION"
        uname -smr
        docker version --format 'Docker {{.Server.Version}}'
        docker compose version
        docker info --format 'Docker CPUs={{.NCPU}} RAM={{.MemTotal}}'
        grep -m1 -E 'model name|Hardware' /proc/cpuinfo || true
    } > "$results/platform.txt"
    for profile in golden dual intake table load1 load4 upgrades; do
        if [[ "$1" != all && "$1" != "$profile" ]]; then continue; fi
        printf 'Starting acceptance/%s\n' "$profile"
        if [[ "$profile" == upgrades ]]; then
            bash "$root/tests/acceptance/upgrades.sh" | awk -v report="$results/upgrades.txt" '
                /^(PR1:|V2-04:|Restore:|Q01\/Q20 PASS|Q20: interrupted)/ { print > report }
                { print }'
        else
            suite "$profile"
        fi
        printf 'PASS %s\n' "$profile" | tee -a "$results/profiles.txt"
    done
}

qa_setup() {
    local volume
    export AFR_EVIDENCE="$results/$kind"
    mkdir "$AFR_EVIDENCE"
    extra+=(-f "$root/infra/compose.acceptance.yaml")
    case "$kind" in
        load1) export AFR_WORKERS=1 ;;
        load4) export AFR_WORKERS=2 ;;
    esac
    [[ -z "$(docker ps -aq --filter "label=com.docker.compose.project=$project")" ]] || fail 'Existing test containers'
    for volume in database originals children; do
        if docker volume inspect "${project}_$volume" >/dev/null 2>&1; then fail 'Existing test volume'; fi
    done
    stack --profile maintenance config --format json |
        python3 -I "$root/tests/acceptance/isolation.py" "$project" "$root" "$scratch" "$AFR_EVIDENCE"
}

qa_pytest() {
    local name=$1
    shift
    stack run --rm --no-deps -T browser python -m pytest -ra -s -p no:cacheprovider \
        --junitxml="/evidence/$name.xml" "$@"
}

qa_sql() {
    [[ "$kind" == load[14] && "$project" =~ ^afr-test-[0-9a-f]{16}$ ]] || fail 'Expected isolated load project'
    stack exec -T db psql -XqAt -v ON_ERROR_STOP=1 -U postgres -d afr "$@"
}

qa_load() {
    local width=${kind#load} replicas=1 i count
    if [[ "$width" == 4 ]]; then
        replicas=2
        stack up -d --no-deps --scale worker=2 worker
    fi
    local -a workers
    local sampler
    mapfile -t workers < <(stack ps -q worker)
    [[ "${#workers[@]}" -eq "$replicas" ]]
    echo "workers=$replicas width=$AFR_WORKERS | runner: 2 standard, 1 archive"
    qa_sql < "$root/tests/acceptance/gates.sql"
    qa_pytest delivery acceptance/test_load.py::test_parallel_delivery
    [[ "$(qa_sql -c 'SELECT (SELECT count(*) FROM files),(SELECT count(*) FROM batch_items),
      (SELECT count(*) FROM runs),(SELECT count(*) FROM jobs)')" == '100|1000|100|100' ]]
    docker stats --no-stream --format '{{.Name}} {{.MemUsage}}' "${workers[@]}" > "$AFR_EVIDENCE/worker-memory.txt" &
    sampler=$!
    qa_sql <<'SQL'
BEGIN;
CREATE TABLE qa_release AS SELECT clock_timestamp() AS released, count(*) AS depth FROM jobs;
UPDATE jobs SET available_at=(SELECT released FROM qa_release) WHERE kind='run';
COMMIT;
SQL
    for ((i=0;i<120;i++)); do
        count=$(qa_sql -c 'SELECT count(*) FROM qa_completed')
        if [[ "$count" == 100 ]]; then break; fi
        sleep .5
    done
    [[ "$count" == 100 ]] || fail 'Missing completions'
    qa_sql < "$root/tests/acceptance/metrics.sql" > "$AFR_EVIDENCE/metrics.json"
    wait "$sampler"
    cat "$AFR_EVIDENCE/worker-memory.txt"
    python3 -I "$root/tests/acceptance/metrics.py" "$AFR_EVIDENCE/metrics.json" "$width"
    qa_pytest replay acceptance/test_load.py::test_replay_after_drain
    [[ "$(qa_sql -c "SELECT (SELECT count(*) FROM files),(SELECT count(*) FROM batch_items),
        (SELECT count(*) FROM runs WHERE status='succeeded'),(SELECT count(*) FROM jobs)")" == '100|1000|100|0' ]]
    if [[ "$width" == 4 ]]; then
        qa_pytest scan acceptance/test_load.py::test_progress_during_scan
        stack restart api worker
        stack up -d --no-recreate --scale worker=2 --wait --wait-timeout 120 api worker
        # The API's own health check cannot detect a stale upstream at the proxy.
        # Keep web running. Only poll the read-only readiness path, never replay the login.
        for ((i=0;i<30;i++)); do
            if stack exec -T web wget -q -O /dev/null http://127.0.0.1/health/ready; then break; fi
            sleep 1
        done
        (( i < 30 )) || fail 'Web proxy did not reconnect to the API after restart'
        qa_pytest scan_restart acceptance/test_load.py::test_cancelled_scan_after_restart
        [[ "$(qa_sql -c "SELECT (SELECT count(*) FROM jobs),
          (SELECT count(*) FROM search_results WHERE outcome='cancelled'),
          (SELECT count(*) FROM runs WHERE status='succeeded')")" == '0|96|101' ]]
    fi
}

qa_run() {
    case "$kind" in
        golden)
            stack exec -T db psql -XqAt -v ON_ERROR_STOP=1 -U postgres -d afr \
                < "$root/tests/acceptance/schema.sql" | tee "$AFR_EVIDENCE/schema.txt"
            qa_pytest golden acceptance/test_golden.py
            stack stop web watcher worker dispatch api
            prepare_database
            start_services
            qa_pytest restore acceptance/test_restore.py
            ;;
        intake)
            qa_pytest intake acceptance/test_intake.py::test_three_channels
            stack restart watcher
            qa_pytest restart acceptance/test_intake.py::test_after_restart
            ;;
        load1|load4) qa_load ;;
        dual|table) qa_pytest "$kind" "acceptance/test_$kind.py" ;;
    esac
    stack run --rm --no-deps -T worker reconcile
}
