#!/usr/bin/env bash
# Q01/Q20: isolated installations. No checkout switches and no real .env.
set -Eeuo pipefail
trap 'printf "Q20 failed at upgrades.sh line %s\n" "$LINENO" >&2' ERR
umask 077
cd -- "$(dirname -- "$0")/../.."
root=$(pwd -P)
legacy=153b4ce943d328e393bcccd674f83c3ef367a9a4cf27cc5fe59e9af0ba01ed7f
editor=5e7eef61291c2512e762d49500afbcb82c36c65075ab9e31f5e6918d102394f9
for rev in "$legacy" "$editor"; do
    git merge-base --is-ancestor "$rev" HEAD || {
        echo "Missing acceptance baseline $rev. Fetch the complete upstream history." >&2
        exit 1
    }
done
for key in "${!AFR_@}" "${!COMPOSE_@}" WATCH_DIR; do unset "$key"; done
[[ "$OSTYPE" == linux* && "$EUID" != 0 ]] || exit 1
export AFR_UID="$EUID" AFR_GID
AFR_GID=$(id -g)
export AFR_TEST_ORIGIN=',http://127.0.0.1' AFR_TEST_PASSWORD
AFR_TEST_PASSWORD=$(openssl rand -hex 24)
tmp=$(mktemp -d /tmp/afr-upgrade.XXXXXXXXXX)
prefix="afr-test-$(openssl rand -hex 8)"
http_image="$prefix-probe:local"
runner_pid=
built_client=no
declare -a projects=()
declare -A sources=()

stack() {
    docker compose --project-directory "$src" --env-file "$tmp/$project.env" \
        -p "$project" -f "$src/compose.yaml" "$@"
}
one() { stack run --rm --no-deps -T "$@"; }
sql() { stack exec -T db psql -XqAt -v ON_ERROR_STOP=1 -U postgres -d afr -c "$1"; }
expect_sql() {
    local actual
    actual=$(sql "$1")
    if [[ "$actual" != "$2" ]]; then
        echo "Q20: database assertion failed: $1" >&2
        return 1
    fi
}
stop_runner() {
    if [[ -n "$runner_pid" ]]; then
        kill -TERM "$runner_pid" 2>/dev/null || true
        wait "$runner_pid" || true
        runner_pid=
    fi
}
cleanup() {
    local status=$? tag
    trap - EXIT
    [[ "$tmp" =~ ^/tmp/afr-upgrade\.[[:alnum:]]{10}$ && "$prefix" =~ ^afr-test-[a-f0-9]{16}$ ]] || exit 1
    stop_runner
    for project in "${projects[@]}"; do
        [[ "$project" =~ ^$prefix-(legacy|editor|restore)$ ]] || exit 1
        src=${sources[$project]}
        stack --profile maintenance down --volumes --rmi local || status=1
        for tag in "$project-backend:local" "$project-web:latest"; do
            if docker image inspect "$tag" >/dev/null 2>&1; then
                docker image rm "$tag" >/dev/null || status=1
            fi
        done
        while read -r tag; do
            if [[ "$tag" == "$project-env-"*:local ]]; then
                docker image rm "$tag" >/dev/null || status=1
            fi
        done < <(docker image ls --filter "label=afr.owner=$project" --format '{{.Repository}}:{{.Tag}}')
    done
    if [[ "$built_client" == yes ]] && docker image inspect "$http_image" >/dev/null 2>&1; then
        docker image rm "$http_image" >/dev/null || status=1
    fi
    rm -rf -- "$tmp"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir "$tmp/proof" "$tmp/backup"
# Each baseline is unpacked separately. Docker COPY needs world-readable source files.
for rev in "$legacy" "$editor"; do
    mkdir "$tmp/$rev"
    (umask 022; git archive "$rev" | tar -xf - -C "$tmp/$rev")
done

validate() {
    local rendered
    [[ "$inbox" == "$tmp/$project-inbox" && "$(realpath "$inbox")" == "$inbox" ]]
    [[ "$src" == "$root" || "$src" == "$tmp/$legacy" || "$src" == "$tmp/$editor" ]]
    rendered=$(stack --profile maintenance config --format json)
    # Inspect rendered mounts privately, never echo the expanded Compose file.
    python3 -I -c '
import json, sys
from pathlib import Path
project, inbox, src = sys.argv[1:]
config = json.load(sys.stdin)
assert config["name"] == project
assert set(config["volumes"]) in ({"database","originals"},{"database","originals","children"})
for k,v in config["volumes"].items():
    assert not v.get("external") and v["name"] == project+"_"+k
for service in config["services"].values():
    for mount in service.get("volumes",[]):
        if mount["type"] == "bind":
            assert mount["read_only"]
            assert mount["source"] in (inbox, str(Path(src)/"infra/01-roles.sql"))
assert any(m["source"] == inbox for m in config["services"]["watcher"]["volumes"])
' "$project" "$inbox" "$src" <<< "$rendered"
}
new_project() {
    local name=$1 key val config
    project="$prefix-$name"
    src=$2
    inbox="$tmp/$project-inbox"
    config="$tmp/$project.env"
    printf 'Q20: isolated profile %s, source %s\n' "$project" "$3"
    [[ -z "$(docker ps -aq --filter "label=com.docker.compose.project=$project")" ]]
    for key in "$project-backend:local" "$project-web:latest"; do
        if docker image inspect "$key" >/dev/null 2>&1; then
            echo 'Q20: refusing an existing stack image' >&2
            exit 1
        fi
    done
    for key in database originals children; do
        if docker volume inspect "${project}_$key" >/dev/null 2>&1; then
            echo "Q20: refusing an existing volume" >&2
            exit 1
        fi
    done
    mkdir "$inbox"
    if [[ "$name" == restore ]]; then
        sed -e "s|^WATCH_DIR=.*|WATCH_DIR=$inbox|" \
            -e "s|^COMPOSE_PROJECT_NAME=.*|COMPOSE_PROJECT_NAME=$project|" \
            -e "s|^AFR_RUNNER_SECRET=.*|AFR_RUNNER_SECRET=$(openssl rand -hex 32)|" \
            "$tmp/backup/config" > "$config"
    else
        while IFS='=' read -r key val; do
            case "$key" in
                ''|'#'*) continue ;;
                COMPOSE_PROJECT_NAME) val=$project ;;
                AFR_PORT|AFR_RUNNER_PORT) val=0 ;;
                WATCH_DIR) val=$inbox ;;
                AFR_WATCH_SECONDS) val=0.5 ;;
                *) if [[ "$val" == GENERATE ]]; then val=$(openssl rand -hex 32); fi ;;
            esac
            printf '%s=%s\n' "$key" "$val"
        done < "$root/.env.example" > "$config"
        if [[ "$name" == legacy ]]; then
            for key in AFR_PASSWORD AFR_SESSION_SECRET AFR_API_KEY; do
                printf '%s=%s\n' "$key" "$(openssl rand -hex 32)"
            done >> "$config"
        fi
    fi
    validate
    projects+=("$project")
    sources[$project]=$src
}

prepare() {
    stack build api web
    stack up -d --wait --wait-timeout 120 db
    one storage-init
    one migrate
    stack exec -T db psql -X -U postgres -d afr < "$src/infra/verify.sql"
}
activate_current() {
    stack down --rmi local
    src=$root
    validate
    sources[$project]=$src
    prepare
    one migrate
    expect_sql "SELECT max(version) FROM schema_migrations" 0007
    expect_sql "SELECT count(*) FROM search_pending" 0
}
admin() { printf '%s\n' "$AFR_TEST_PASSWORD" | one api admin-create; }
up() { stack up -d --wait --wait-timeout 150 worker watcher dispatch api web; }
runner() {
    local address i secret
    docker build --target runner -f "$src/backend/Dockerfile" --output "type=local,dest=$tmp/bin" "$src"
    chmod 700 "$tmp/bin/runner"
    address=$(stack port dispatch 8010)
    [[ "$address" =~ ^127\.0\.0\.1:[0-9]+$ ]]
    secret=$(sed -n 's/^AFR_RUNNER_SECRET=//p' "$tmp/$project.env")
    XDG_CACHE_HOME="$tmp/cache" AFR_PROJECT="$project" AFR_RUNNER_SECRET="$secret" \
        AFR_RUNNER_PORT="${address##*:}" "$tmp/bin/runner" > "$tmp/runner.log" 2>&1 &
    runner_pid=$!
    for ((i=0; i<480; i++)); do
        if grep -q 'runner ready' "$tmp/runner.log"; then return; fi
        kill -0 "$runner_pid" 2>/dev/null || break
        sleep 1
    done
    echo "Q20: sandbox did not start" >&2
    return 1
}
probe() {
    local web
    web=$(stack ps -q web)
    [[ "$web" =~ ^[a-f0-9]+$ ]]
    docker run --rm --init --network "container:$web" --user "$AFR_UID:$AFR_GID" \
        -e AFR_URL=http://127.0.0.1 -e AFR_TESTING=1 -e AFR_TEST_PASSWORD \
        -e AFR_API_KEY -e AFR_PASSWORD \
        -v "$root/tests/fixtures:/tests/fixtures:ro" \
        -v "$root/tests/acceptance:/tests/acceptance:ro" \
        -v "$tmp/proof:/proof" "$http_image" python -m acceptance.upgrade_api "$1"
}

# The fixture uses PR #1's Python package and its own real storage and queue.
new_project legacy "$tmp/$legacy" "$legacy"
if docker image inspect "$http_image" >/dev/null 2>&1; then exit 1; fi
docker build -t "$http_image" "$root/infra/e2e"
built_client=yes
prepare
expect_sql 'SELECT version_num FROM alembic_version' 0001
export AFR_PASSWORD AFR_API_KEY
AFR_PASSWORD=$(sed -n 's/^AFR_PASSWORD=//p' "$tmp/$project.env")
AFR_API_KEY=$(sed -n 's/^AFR_API_KEY=//p' "$tmp/$project.env")
stack up -d --wait --wait-timeout 150 worker watcher api web
probe legacy
stack stop web api worker watcher
one -e AFR_TESTING=1 -v "$inbox:/inbox" -v "$root/tests/upgrade/seed_v1.py:/app/seed.py:ro" \
    api python /app/seed.py
expect_sql 'SELECT count(*) FROM jobs' 2
legacy_rows() {
    sql "SELECT run_id,sha256,reason,status,version,snapshot,trace FROM runs ORDER BY run_id;
         SELECT run_id,attempt,lease_until FROM jobs ORDER BY run_id;
         SELECT batch_id,position,sha256,status,run_id FROM batch_items ORDER BY batch_id,position;
         SELECT name,fingerprint,batch_id,sha256 FROM watch_entries ORDER BY name;
         SELECT sha256,sha1,md5,size FROM files ORDER BY sha256"
}
legacy_rows > "$tmp/old"
activate_current
legacy_rows > "$tmp/after"
cmp "$tmp/old" "$tmp/after"
expect_sql "SELECT count(*) FROM sessions" 0
admin
up
probe verify-legacy
unset AFR_PASSWORD AFR_API_KEY
expect_sql "SELECT count(*) FROM batches WHERE channel='watcher'" 1
one worker reconcile
stack down

# Stage 04 archive, including a real graph, library and two equal child objects.
archive_rows() {
    sql "SELECT to_jsonb(t) FROM files t ORDER BY sha256;
         SELECT to_jsonb(t) FROM batches t ORDER BY batch_id;
         SELECT to_jsonb(t) FROM batch_items t ORDER BY batch_id,position;
         SELECT to_jsonb(t) FROM runs t ORDER BY run_id;
         SELECT to_jsonb(t) FROM executions t ORDER BY id;
         SELECT to_jsonb(t) FROM artifacts t ORDER BY artifact_id;
         SELECT to_jsonb(t) FROM steps t ORDER BY activation_id;
         SELECT to_jsonb(t) FROM action_results t ORDER BY activation_id;
         SELECT to_jsonb(t) FROM library t ORDER BY id;
         SELECT to_jsonb(t) FROM revisions t ORDER BY id;
         SELECT to_jsonb(t) FROM revision_state t ORDER BY revision;
         SELECT to_jsonb(t) FROM graph_documents t ORDER BY id;
         SELECT to_jsonb(t) FROM graph_library t ORDER BY version_id,dependency;
         SELECT to_jsonb(t) FROM graph_versions t ORDER BY id;
         SELECT to_jsonb(t) FROM graph_active t"
}
check_archive() {
    archive_rows > "$tmp/current"
    cmp "$tmp/backup/manifest" "$tmp/current"
    expect_sql "SELECT count(*) FROM jobs" 0
    expect_sql "SELECT count(*) FROM search_pending" 0
    expect_sql "SELECT count(*) FROM search_origins o FULL JOIN search_documents d USING(source_id)
        WHERE o.kind IS DISTINCT FROM d.kind OR d.field_count<>(SELECT count(*) FROM search_fields f WHERE f.source_id=d.source_id)" 0
    one worker reconcile
}
new_project editor "$tmp/$editor" "$editor"
prepare
expect_sql 'SELECT max(version) FROM schema_migrations' 0005
admin
up
runner
probe seed
stop_runner
stack stop web api worker dispatch watcher
expect_sql 'SELECT count(*) FROM runs' 1
expect_sql 'SELECT count(*) FROM batch_items' 105
expect_sql 'SELECT count(*) FROM action_results' 4
archive_rows > "$tmp/backup/manifest"
activate_current
check_archive

# Deterministically interrupt the *second* page of the real reindex command.
# A test trigger stops at the last key only in this offline disposable DB.
sql 'CREATE FUNCTION acceptance_pause() RETURNS trigger LANGUAGE plpgsql AS $$
     BEGIN
       IF NEW.source_id = (SELECT max(source_id) FROM search_documents) THEN
          PERFORM pg_sleep(90);
       END IF;
       RETURN NEW;
     END $$;
     CREATE TRIGGER pause_page BEFORE INSERT ON search_documents
         FOR EACH ROW EXECUTE FUNCTION acceptance_pause()'
one migrate search-reindex > "$tmp/interruption.log" 2>&1 &
job=$!
pending=0
for ((i=0;i<60;i++)); do
    pending=$(sql "SELECT count(*) FROM search_pending WHERE
        EXISTS(SELECT FROM search_state WHERE building) AND
        EXISTS(SELECT FROM pg_stat_activity WHERE usename='afr_owner'
               AND datname='afr' AND wait_event='PgSleep')")
    (( pending > 0 )) && break
    kill -0 "$job" || break
    sleep .5
done
(( pending > 0 && pending < 100 ))
expect_sql "SELECT pg_terminate_backend(pid) FROM pg_stat_activity
            WHERE usename='afr_owner' AND datname='afr' AND wait_event='PgSleep'" t
if wait "$job"; then echo 'Interrupted reindex unexpectedly succeeded' >&2; exit 1; fi
expect_sql "SELECT count(*) FROM search_pending" "$pending"
sql 'DROP TRIGGER pause_page ON search_documents; DROP FUNCTION acceptance_pause()'
one migrate search-reindex
one migrate search-reindex
check_archive
echo "Q20: interrupted after first 100 indexed documents, resumed $pending pending keys"
up
probe check
stack stop web api worker dispatch watcher
check_archive
env_id=$(sql "SELECT manifest->>'image' FROM revision_state WHERE manifest IS NOT NULL")
[[ "$env_id" =~ ^sha256:[0-9a-f]{64}$ ]]
env_tag=$(docker image inspect --format '{{range .RepoTags}}{{println .}}{{end}}' "$env_id" |
    sed 's|^docker.io/library/||' | grep -E "^$project-env-[a-f0-9]{20}:local$")
[[ "$env_tag" == "$project-env-"*:local && "$env_tag" != *$'\n'* ]]
[[ "$(docker image inspect -f '{{index .Config.Labels "afr.owner"}}' "$env_tag")" == "$project" ]]
stack down

# Same-host physical restore, matching the documented cold-backup procedure.
image=postgres:16.16-bookworm@sha256:13549a9e842d6c688c77087e518976f54fa998fb961eeb642e9f86ff0af27caa
cp "$tmp/$project.env" "$tmp/backup/config"
tar -C "$inbox" -cpf "$tmp/backup/inbox.tar" .
git rev-parse HEAD > "$tmp/backup/revision"
docker image save "$env_tag" > "$tmp/backup/environment.tar"
for v in database originals children; do
    vol="${project}_$v"
    [[ "$(docker volume inspect -f '{{index .Labels "com.docker.compose.project"}}' "$vol")" == "$project" ]]
    docker run --rm --network none --entrypoint tar -v "$vol:/source:ro" \
        "$image" -C /source -cpf - . > "$tmp/backup/$v.tar"
    tar -tf "$tmp/backup/$v.tar" > /dev/null
done
# Only this temporary project's environment tag is removed, never a base.
docker image rm "$env_tag" >/dev/null
new_project restore "$root" "$(git rev-parse HEAD)"
tar -C "$inbox" -xpf "$tmp/backup/inbox.tar"
[[ "$(cat "$tmp/backup/revision")" == "$(git rev-parse HEAD)" ]]
for v in database originals children; do
    vol="${project}_$v"
    docker volume create --label "com.docker.compose.project=$project" \
        --label "com.docker.compose.volume=$v" "$vol" >/dev/null
    docker run --rm -i --network none --entrypoint tar -v "$vol:/restore" \
        "$image" -C /restore -xpf - < "$tmp/backup/$v.tar"
done
docker image load -i "$tmp/backup/environment.tar" >/dev/null
[[ "$(docker image inspect -f '{{.Id}}' "$env_tag")" == "$env_id" ]]
prepare
check_archive
up
runner
probe restored
stop_runner
one worker reconcile
printf 'Q01/Q20 PASS | PR1 %s | editor %s | target %s\n' "$legacy" "$editor" "$(git rev-parse HEAD)"
