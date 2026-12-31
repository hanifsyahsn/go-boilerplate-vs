#!/bin/bash
# Stub docker for the deploy script tests: logs every call to $STATE/calls and keeps the containers as files under
# $STATE (exists/<name>, running/<name>, restarting/<name> = crash-looping under the restart policy,
# healthy/<service> = the version its /healthz reports).
echo "docker $*" >>"$STATE/calls"

container() {
    case $1 in
        app) echo go_boilerplate_vs_api ;;
        app_blue) echo go_boilerplate_vs_api_blue ;;
        app_green) echo go_boilerplate_vs_api_green ;;
        *) echo "stub docker: unknown service $1" >&2; exit 99 ;;
    esac
}

case $1 in
    image) [ -e "$STATE/image" ] ;;
    ps)
        # Like docker: name=^X$ matches the one container X, a plain name=X every container whose name holds X.
        # Like docker: several status filters match any of them; no status filter and no -a = running only.
        all=0 filter="" dirs=""
        for arg in "$@"; do
            case $arg in
                -aq) all=1 ;;
                name=*) filter=${arg#name=} ;;
                status=running) dirs="$dirs running" ;;
                status=restarting) dirs="$dirs restarting" ;;
            esac
        done
        if [ -z "$dirs" ]; then
            if [ "$all" = 1 ]; then dirs=exists; else dirs=running; fi
        fi
        for dir in $dirs; do for file in "$STATE/$dir"/*; do
            [ -e "$file" ] || continue
            name=${file##*/}
            case $filter in
                ^*\$) [ "$name" = "${filter:1:${#filter}-2}" ] && echo 0123456789ab ;;
                *) [[ $name == *"$filter"* ]] && echo 0123456789ab ;;
            esac
        done; done
        true
        ;;
    kill) rm -f "$STATE/running/${!#}" ;;
    logs) echo "a log line of ${!#}" ;;
    exec) echo 10001 ;;
    images) cat "$STATE/dangling" 2>/dev/null || true ;;
    rmi)
        if [ -e "$STATE/inuse/$2" ]; then
            echo "Error response from daemon: conflict: unable to delete $2 - image is being used by stopped container" >&2
            exit 1
        fi
        ;;
    compose)
        shift
        if [ "$1" = --profile ]; then shift 2; fi
        cmd=$1 service=${!#}
        case $cmd in
            build) ;;
            up)
                name=$(container "$service")
                touch "$STATE/exists/$name" "$STATE/running/$name"
                rm -f "$STATE/restarting/$name"
                if [ -e "$STATE/up_fails" ]; then
                    echo "Error response from daemon: driver failed programming external connectivity" >&2
                    exit 1
                fi
                if [ -e "$STATE/broken/$service" ]; then
                    rm -f "$STATE/healthy/$service"
                else
                    cat "$STATE/starts_version" 2>/dev/null >"$STATE/healthy/$service" || echo "$VERSION" >"$STATE/healthy/$service"
                fi
                ;;
            start) touch "$STATE/running/$(container "$service")"; rm -f "$STATE/restarting/$(container "$service")" ;;
            stop) rm -f "$STATE/running/$(container "$service")" "$STATE/restarting/$(container "$service")" ;;
            rm)
                # Like docker compose rm -f without -s: a running (or restarting) container is left as it is.
                name=$(container "$service")
                [ -e "$STATE/running/$name" ] || [ -e "$STATE/restarting/$name" ] || rm -f "$STATE/exists/$name" "$STATE/healthy/$service"
                ;;
            *) echo "stub docker: unexpected compose call $*" >&2; exit 99 ;;
        esac
        ;;
    *) echo "stub docker: unexpected call $*" >&2; exit 99 ;;
esac
