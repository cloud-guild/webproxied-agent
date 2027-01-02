#!/bin/sh
set -u
umask 022
cd /
PATH=/usr/sbin:/usr/bin:/sbin:/bin
LC_ALL=C
LANG=C
HOME=/root
DEBIAN_FRONTEND=noninteractive
APT_LISTCHANGES_FRONTEND=none
NEEDRESTART_SUSPEND=1
export PATH LC_ALL LANG HOME DEBIAN_FRONTEND APT_LISTCHANGES_FRONTEND NEEDRESTART_SUSPEND

HELPER_VERSION=4
UNITS_VERSION=1
AGENT_USER="webproxied-agent"
REQUEST="/opt/webproxied-agent/os-update/request"
STATE_DIR="/var/lib/webproxied-agent-os-update"
LOCK_FILE="/run/webproxied-agent-os-update.lock"
UNIT="webproxied-agent-os-update.service"
MAX_REQUEST=32768
MAX_EXCLUDE=50
MAX_AHEAD=86700
MAX_UPGRADES_PER_DAY=6
MAX_RESTARTS_PER_DAY=10
MAX_REQUESTS_PER_DAY=200
TIME_LIMIT=3600
LOCK_LIMIT=600
LOCK_RETRY=10
REBOOT_DELAY=60
MAX_SERVICES=50
SERVICE_LIMIT=300
SERVICES_LIMIT=1200
SERVICE_SETTLE=3
MAX_LOG=8000
CORE_PACKAGES="kernel kernel-core kernel-rt kernel-rt-core kernel-64k kernel-64k-core glibc linux-firmware systemd udev openssl-libs gnutls dbus dbus-broker dbus-daemon microcode_ctl zlib"
KERNEL_SERIES="^kernel[0-9]+[.][0-9]+$"

STOPPED=0
RUNNING=0
WORK=""
DNF_RELEASE=""

now() {
    date -u +%s
}

iso_now() {
    date -u +%Y-%m-%dT%H:%M:%SZ
}

as_agent() {
    setpriv --reuid="$AGENT_USER" --regid="$AGENT_USER" --clear-groups --no-new-privs timeout 5 "$@" < /dev/null 2>/dev/null
}

put() {
    cat > "$STATE_DIR/$1.new" \
        && chgrp "$AGENT_USER" "$STATE_DIR/$1.new" \
        && chmod 0640 "$STATE_DIR/$1.new" \
        && sync "$STATE_DIR/$1.new" \
        && mv -f "$STATE_DIR/$1.new" "$STATE_DIR/$1"
}

save_run() {
    put run <<RUN
id=$ID
action=$ACTION
state=$1
boot_id=$(cat /proc/sys/kernel/random/boot_id)
started_at=$STARTED_AT
finished_at=$FINISHED_AT
exit_code=$EXIT_CODE
error=$ERROR
warning=$WARNING
reboot_required=$REBOOT_REQUIRED
RUN
}

matches() {
    printf '%s\n' "$1" | grep -Eqx -- "$2"
}

parse_request() {
    count=0
    services=0
    names=0
    [ "$(wc -c < "$WORK/request")" -lt "$MAX_REQUEST" ] || return 1
    [ "$(tr -d '\n -~' < "$WORK/request" | wc -c)" -eq 0 ] || return 1
    while IFS= read -r line; do
        value="${line#*=}"
        case "$line" in
            id=*)
                [ -z "$ID" ] || return 1
                matches "$value" '[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}' || return 1
                ID="$value"
                ;;
            action=check | action=upgrade | action=restart_services)
                [ -z "$ACTION" ] || VALID=0
                ACTION="$value"
                ;;
            reboot=never | reboot=if_needed)
                [ -z "$REBOOT" ] || VALID=0
                REBOOT="$value"
                ;;
            not_after=*)
                if [ -z "$NOT_AFTER" ] && matches "$value" '[1-9][0-9]{0,11}'; then
                    NOT_AFTER="$value"
                else
                    VALID=0
                fi
                ;;
            exclude=*)
                count=$((count + 1))
                if [ "$count" -le "$MAX_EXCLUDE" ] && matches "$value" '[A-Za-z0-9][A-Za-z0-9+._-]{0,127}[*]?'; then
                    printf '%s\n' "$value" >> "$WORK/exclude"
                else
                    VALID=0
                fi
                ;;
            service_exclude=*)
                services=$((services + 1))
                if [ "$services" -le "$MAX_EXCLUDE" ] && matches "$value" '[A-Za-z0-9][A-Za-z0-9@:._\\-]{0,127}[*]?'; then
                    printf '%s\n' "${value%.service}" >> "$WORK/service_exclude"
                else
                    VALID=0
                fi
                ;;
            service=*)
                names=$((names + 1))
                if [ "$names" -le "$MAX_SERVICES" ] && matches "$value" '[A-Za-z0-9][A-Za-z0-9@:._\\-]{0,254}'; then
                    printf '%s.service\n' "${value%.service}" >> "$WORK/service_names"
                else
                    VALID=0
                fi
                ;;
            *) VALID=0 ;;
        esac
    done < "$WORK/request"
    [ -n "$ID" ] || return 1
    [ -n "$ACTION" ] && [ -n "$NOT_AFTER" ] || VALID=0
    if [ "$ACTION" = "restart_services" ]; then
        [ -z "$REBOOT" ] && [ "$count" = "0" ] && [ "$names" -gt 0 ] || VALID=0
    else
        [ -n "$REBOOT" ] && [ "$names" = "0" ] || VALID=0
    fi
    return 0
}

seen() {
    [ -f "$STATE_DIR/ids" ] || return 1
    awk -v id="$ID" 'tolower($2) == tolower(id) { found = 1 } END { exit !found }' "$STATE_DIR/ids"
}

remember() {
    {
        [ ! -f "$STATE_DIR/ids" ] || awk -v from="$(($(now) - 604800))" '$1 >= from' "$STATE_DIR/ids"
        echo "$(now) $ID $1"
    } | put ids
}

requests_today() {
    [ -f "$STATE_DIR/ids" ] || { echo 0; return; }
    awk -v from="$(($(now) - 86400))" -v action="$1" '$1 >= from && (action == "" || $3 == action) { n++ } END { print n + 0 }' "$STATE_DIR/ids"
}

note() {
    printf '== %s %s\n' "$(iso_now)" "$1" >> "$LOG"
}

nap() {
    sleep "$1" 9>&- &
    wait $! || true
}

supervise() {
    interruptible="$1"
    shift
    "$@" >> "$LOG" 2>&1 < /dev/null 9>&- &
    child=$!
    while :; do
        before="$STOPPED"
        wait "$child"
        CMD_RC=$?
        [ "$STOPPED" != "$before" ] || break
        [ "$interruptible" = "0" ] || kill -TERM "$child" 2>/dev/null || true
    done
}

is_locked() {
    if [ "$MANAGER" = "dnf" ]; then
        [ "$CMD_RC" = "200" ]
        return
    fi
    tail -c "+$(($1 + 1))" "$LOG" | grep -Eq '^E: (Could not get lock|Unable to (acquire|lock))'
}

step() {
    kind="$1"
    shift
    lock_until=$(($(now) + LOCK_LIMIT))
    while :; do
        [ "$STOPPED" = "0" ] || { ERROR="interrupted"; return 1; }
        left=$((DEADLINE - $(now)))
        [ "$left" -gt 0 ] || { ERROR="timeout"; return 1; }
        offset="$(wc -c < "$LOG")"
        if [ "$kind" = "fetch" ]; then
            supervise 1 timeout -k 30 "$left" "$@"
        else
            supervise 0 "$@"
        fi
        EXIT_CODE="$CMD_RC"
        [ "$CMD_RC" != "0" ] || return 0
        if is_locked "$offset"; then
            [ "$(now)" -lt "$lock_until" ] || { ERROR="locked"; return 1; }
            nap "$LOCK_RETRY"
            continue
        fi
        if [ "$kind" = "fetch" ]; then
            [ "$STOPPED" = "0" ] || { ERROR="interrupted"; return 1; }
            [ "$(now)" -lt "$DEADLINE" ] || { ERROR="timeout"; return 1; }
        fi
        ERROR="package_manager"
        return 1
    done
}

dnf_step() {
    kind="$1"
    shift
    step "$kind" dnf -y $DNF_RELEASE --setopt=exit_on_lock=True "$@"
}

apt_step() {
    kind="$1"
    shift
    step "$kind" apt-get -y "$@"
}

dnf_upgrade() {
    kind="$1"
    shift
    set -- "$@" --nobest
    while IFS= read -r name; do
        set -- "$@" "--exclude=$name"
    done < "$WORK/exclude"
    dnf_step "$kind" "$@" upgrade
}

apt_upgrade() {
    kind="$1"
    shift
    apt_step "$kind" "$@" --with-new-pkgs -o "Dir::Etc::Preferences=$WORK/preferences" \
        -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold upgrade
}

apt_preferences() {
    {
        while IFS= read -r name; do
            printf 'Package: %s\nPin: version *\nPin-Priority: -1\n\n' "$name"
        done < "$WORK/exclude"
        [ ! -f /etc/apt/preferences ] || cat /etc/apt/preferences
    } > "$WORK/preferences"
}

restore_lists() {
    [ -d /var/lib/apt/lists.webproxied ] || return 0
    if [ "$1" = "1" ]; then
        find /var/lib/apt/lists -mindepth 1 -maxdepth 1 ! -name lock ! -name partial -exec rm -rf {} +
        find /var/lib/apt/lists.webproxied -mindepth 1 -maxdepth 1 -exec mv -f {} /var/lib/apt/lists/ \;
    fi
    rm -rf /var/lib/apt/lists.webproxied
}

clean_cache() {
    note "パッケージのキャッシュを消して、取り直します"
    if [ "$MANAGER" = "dnf" ]; then
        dnf_step fetch clean all || [ "$ERROR" = "package_manager" ] || return 1
        find /var/cache/dnf -mindepth 1 -maxdepth 1 ! -name '*.pid' -exec rm -rf {} + 2>/dev/null
        return 0
    fi
    apt_step fetch clean || [ "$ERROR" = "package_manager" ] || return 1
    restore_lists 1
    mkdir -m 0755 /var/lib/apt/lists.webproxied || return 1
    find /var/lib/apt/lists -mindepth 1 -maxdepth 1 ! -name lock ! -name partial -exec mv -f {} /var/lib/apt/lists.webproxied/ \;
    find /var/lib/apt/lists/partial -mindepth 1 -delete 2>/dev/null || true
}

refresh_dnf() {
    ! dnf_step fetch '--setopt=*.skip_if_unavailable=False' --refresh makecache || return 0
    [ "$ERROR" = "package_manager" ] && [ "$RETRY" = "1" ] || return 1
    note "読めないリポジトリがあるため、設定で飛ばしてよいものを除いて続けます"
    dnf_step fetch --refresh makecache || return 1
    supervise 1 timeout 300 sh -c 'out="$1"
        shift
        dnf -C -q "$@" repoquery --available --qf "%{name}" > "$out"' sh "$WORK/readable" $DNF_RELEASE --setopt=exit_on_lock=True
    if [ "$CMD_RC" != "0" ] || ! [ -s "$WORK/readable" ]; then
        ERROR="package_manager"
        return 1
    fi
    ERROR=""
    WARNING="repositories_incomplete"
}

refresh() {
    if [ "$MANAGER" = "dnf" ]; then
        refresh_dnf
        return
    fi
    if apt_step fetch -o APT::Update::Error-Mode=any update; then
        restore_lists 0
        return 0
    fi
    [ "$ERROR" = "package_manager" ] && [ "$RETRY" = "1" ] || return 1
    note "読めないリポジトリがあるため、読めるものだけで続けます"
    if { apt_step fetch update || [ "$ERROR" = "package_manager" ]; } \
        && [ -n "$(find /var/lib/apt/lists -maxdepth 1 -type f -name '*Release' | head -n 1)" ]; then
        ERROR=""
        WARNING="repositories_incomplete"
        restore_lists 0
        return 0
    fi
    ERROR="${ERROR:-package_manager}"
    restore_lists 1
    return 1
}

snapshot() {
    if [ "$MANAGER" = "dnf" ]; then
        rpm -qa --qf '%{INSTALLTIME}\t%{NAME}\t%{ARCH}\t%|EPOCH?{%{EPOCH}:}:{}|%{VERSION}-%{RELEASE}\n' 2>/dev/null \
            | grep -v "$(printf '\tgpg-pubkey\t')" | sed 's/	0:\([^	]*\)$/	\1/' | sort -n | cut -f 2-
    else
        dpkg-query -W -f '${db:Status-Abbrev}\t${Package}\t${Architecture}\t${Version}\n' 2>/dev/null \
            | awk -F '\t' '$1 !~ /^.[nc]/' | cut -f 2-
    fi
}

changes() {
    awk -F '\t' '
        function split_versions(list, set,   n, i, parts) {
            n = split(list, parts, " ")
            for (i = 1; i <= n; i++) set[parts[i]] = 1
            return n
        }
        FNR == NR { old[$1 FS $2] = old[$1 FS $2] " " $3; keys[$1 FS $2] = 1; next }
        { new[$1 FS $2] = new[$1 FS $2] " " $3; keys[$1 FS $2] = 1 }
        END {
            for (k in keys) {
                if (old[k] == new[k]) continue
                split("", o); split("", n)
                no = split_versions(old[k], o)
                nn = split_versions(new[k], n)
                split(k, id, FS)
                if (no <= 1 && nn <= 1) {
                    from = substr(old[k], 2); to = substr(new[k], 2)
                    if (from != to) print id[1] FS from FS to
                    continue
                }
                for (v in o) if (!(v in n)) print id[1] FS v FS ""
                for (v in n) if (!(v in o)) print id[1] FS "" FS v
            }
        }' "$1" "$2" | sort -u
}

upgrade_once() {
    refresh || return 1
    if [ "$MANAGER" = "dnf" ]; then
        dnf_upgrade fetch --downloadonly || return 1
        dnf_upgrade apply -C
        return
    fi
    if [ -n "$(dpkg --audit 2>/dev/null)" ] || [ -n "$(ls -A /var/lib/dpkg/updates 2>/dev/null)" ]; then
        note "途中で止まっていたパッケージの設定を、先に済ませます"
        step apply dpkg --force-confdef --force-confold --configure -a || return 1
    fi
    apt_preferences
    apt_upgrade fetch --download-only || return 1
    apt_upgrade apply --no-download
}

upgrade() {
    RETRY=0
    upgrade_once && return 0
    [ "$ERROR" = "package_manager" ] || return 1
    snapshot > "$WORK/after"
    cmp -s "$WORK/before" "$WORK/after" || return 1
    RETRY=1
    clean_cache || return 1
    ERROR=""
    upgrade_once
}

refresh_or_clean() {
    RETRY=0
    refresh && return 0
    [ "$ERROR" = "package_manager" ] || return 1
    RETRY=1
    clean_cache || return 1
    ERROR=""
    refresh
}

available_dnf() {
    supervise 1 timeout 300 sh -c 'work="$1"
        shift
        dnf -C -q "$@" repoquery --upgrades --latest-limit=1 --qf "%{name}\t%{arch}\t%{evr}" > "$work/upgrades" || exit 1
        dnf -C -q "$@" updateinfo list --updates --security > "$work/security" || exit 1
        dnf -C -q "$@" updateinfo list --all > "$work/advisories" || exit 1' sh "$WORK" $DNF_RELEASE --setopt=exit_on_lock=True
    [ "$CMD_RC" = "0" ] || return 1
    known=0
    [ ! -s "$WORK/advisories" ] || known=1
    snapshot > "$WORK/installed"
    awk -F '\t' -v known="$known" -v installed="$WORK/installed" -v security="$WORK/security" '
        BEGIN {
            while ((getline line < installed) > 0) { split(line, p, "\t"); from[p[1] FS p[2]] = p[3] }
            while ((getline line < security) > 0) {
                n = split(line, p, /[ \t]+/)
                nevra = p[n]; arch = nevra
                sub(/^.*\./, "", arch); sub(/\.[^.]*$/, "", nevra); sub(/-[^-]*-[^-]*$/, "", nevra)
                sec[nevra FS arch] = 1
            }
        }
        NF == 3 { print $1 FS from[$1 FS $2] FS $3 FS (known ? (($1 FS $2) in sec ? 1 : 0) : "") }' "$WORK/upgrades" | sort -u > "$WORK/available"
}

available_apt() {
    supervise 1 timeout 300 sh -c 'apt-get -s --with-new-pkgs upgrade > "$1/upgrades"' sh "$WORK"
    [ "$CMD_RC" = "0" ] || return 1
    awk '$1 == "Inst" {
        name = $2; sub(/:.*$/, "", name)
        from = ""; to = $3
        if ($3 ~ /^\[/) { from = $3; to = $4; gsub(/[][]/, "", from) }
        sub(/^\(/, "", to)
        print name "\t" from "\t" to "\t" ($0 ~ /-[Ss]ecurity[,\/: ]/ ? 1 : 0)
    }' "$WORK/upgrades" | sort -u > "$WORK/available"
}

save_available() {
    "available_$MANAGER" || return 1
    { printf 'checked_at=%s\n' "$(iso_now)"; cat "$WORK/available"; } | put available
}

note_skipped() {
    names="$(cut -f 1 "$WORK/available" | sort -u | tr '\n' ' ' | cut -c 1-2000)"
    [ -n "$names" ] || return 0
    note "更新しなかったパッケージ: $names"
    [ "$MANAGER" = "dnf" ] || return 0
    grep -E '^ *(Problem( [0-9]+)?:|- (cannot|package|nothing|conflicting) )' "$LOG" | awk '!seen[$0]++' | head -n 20 | cut -c 1-200 > "$WORK/problems"
    cat "$WORK/problems" >> "$LOG"
}

reboot_required() {
    if [ "$MANAGER" = "apt" ]; then
        if [ -e /run/reboot-required ]; then echo 1; else echo 0; fi
        return
    fi
    boot="$(awk '$1 == "btime" { print $2 }' /proc/stat)"
    [ -n "$boot" ] || return 0
    rpm -qa --qf '%{NAME}\t%{INSTALLTIME}\n' $CORE_PACKAGES 'kernel[0-9]*' 2>/dev/null \
        | awk -F '\t' -v boot="$boot" -v series="$KERNEL_SERIES" '/^kernel[0-9]/ && $1 !~ series { next }
            NF == 2 { known = 1; if ($2 > boot) required = 1 } END { if (known) print required + 0 }'
}

stale_services() {
    files="$(timeout 10 grep -lEs '^[^ ]+ r.x. [^ ]+ [^ ]+ [^ ]+ +/(usr|lib|lib64|bin|sbin|opt)/.* \(deleted\)$' /proc/[0-9]*/maps 2>/dev/null)"
    [ "$?" != "124" ] || return 1
    for file in $files; do
        sed -nE 's#^[0-9]+:[^:]*:/system\.slice/([^/]+\.slice/)*([A-Za-z0-9@:._\\-]+\.service)(/.*)?$#\2#p' "${file%maps}cgroup" 2>/dev/null | head -n 1
    done | grep -Fvx "$UNIT" | sort -u
    return 0
}

critical_service() {
    case "$1" in
        webproxied-agent* | dbus | dbus-* | messagebus | systemd-* | user@* | user-runtime-dir@* | rc-local | rc | rcS | emergency | rescue) return 0 ;;
        *getty | *getty@* | getty-* | autovt@* | plymouth* | display-manager | gdm* | lightdm | sddm | xrdp* | sshd@* | ssh@*) return 0 ;;
        NetworkManager* | network | network-* | networking | networkd-* | ifup@* | wpa_supplicant* | dhclient* | dhcpcd* | cloud-*) return 0 ;;
        firewalld | nftables | iptables | ip6tables | ufw | openvpn* | wg-quick@* | strongswan* | ipsec | tailscaled | cloudflared) return 0 ;;
        docker | docker.* | containerd | containerd-* | podman* | crio | cri-* | kube* | k3s* | k0s* | rke2* | libvirt* | virt* | lxc* | lxd* | incus* | machine-*) return 0 ;;
        auditd | lvm2-* | dm-event | multipathd | iscsi* | mdmonitor* | zfs-* | drbd* | nfs* | rpc* | gluster* | ceph*) return 0 ;;
        corosync* | pacemaker* | pcsd | keepalived) return 0 ;;
    esac
    return 1
}

excluded_service() {
    while IFS= read -r pattern; do
        case "$pattern" in
            *'*')
                case "$1" in
                    "${pattern%?}"*) return 0 ;;
                esac
                ;;
            "$1") return 0 ;;
        esac
    done < "$WORK/service_exclude"
    return 1
}

package_busy() {
    if [ "$MANAGER" = "dnf" ]; then
        set -- "$(rpm --eval '%{_dbpath}' 2>/dev/null)/.rpm.lock" /var/lib/rpm/.rpm.lock
    else
        set -- /var/lib/dpkg/lock-frontend /var/lib/dpkg/lock
    fi
    for file; do
        inode="$(stat -L -c %i "$file" 2>/dev/null)" || continue
        ! awk -v inode="$inode" '$2 != "->" && $4 == "WRITE" { split($6, part, ":"); if (part[3] == inode) busy = 1 } END { exit !busy }' /proc/locks \
            || return 0
    done
    return 1
}

wait_packages() {
    lock_until=$(($(now) + LOCK_LIMIT))
    noted=0
    while package_busy; do
        [ "$STOPPED" = "0" ] || { ERROR="interrupted"; return 1; }
        [ "$(now)" -lt "$lock_until" ] || { ERROR="locked"; return 1; }
        [ "$noted" = "1" ] || note "ほかのパッケージの更新が終わるのを待ちます"
        noted=1
        nap "$LOCK_RETRY"
    done
}

unit_property() {
    sed -n "s/^$1=//p" "$WORK/unit" | head -n 1
}

dependents() {
    printf '%s\n' "$1" > "$WORK/dependents"
    pending="$(unit_property RequiredBy) $(unit_property RequisiteOf) $(unit_property BoundBy) $(unit_property ConsistsOf)"
    while [ -n "$pending" ]; do
        next=""
        for dependent in $pending; do
            case "$dependent" in
                *.service) ;;
                *) continue ;;
            esac
            ! grep -Fqx -- "$dependent" "$WORK/dependents" || continue
            printf '%s\n' "$dependent" >> "$WORK/dependents"
            next="$next $(timeout 30 systemctl show -p RequiredBy -p RequisiteOf -p BoundBy -p ConsistsOf --value -- "$dependent" 2>/dev/null | tr '\n' ' ')"
        done
        pending="$next"
    done
    tail -n +2 "$WORK/dependents"
}

unwanted_dependent() {
    if critical_service "${1%.service}" || excluded_service "${1%.service}"; then
        return 0
    fi
    [ "$ACTION" = "restart_services" ] && ! grep -Fqx -- "$1" "$WORK/service_names"
}

keep_reason() {
    if critical_service "${1%.service}"; then
        echo "止めると影響が大きいため"
        return 0
    fi
    if excluded_service "${1%.service}"; then
        echo "再起動しない指定のため"
        return 0
    fi
    if [ "$(unit_property LoadState)" != "loaded" ] || [ "$(unit_property ActiveState)" != "active" ]; then
        echo "動いている状態でないため"
        return 0
    fi
    if [ "$(unit_property Type)" = "oneshot" ] || [ "$(unit_property Transient)" = "yes" ] || [ "$(unit_property CanStart)" = "no" ] \
        || [ "$(unit_property RefuseManualStart)" = "yes" ] || [ "$(unit_property RefuseManualStop)" = "yes" ]; then
        echo "再起動できる種類でないため"
        return 0
    fi
    case "$(unit_property ExecStart | sed -n 's#^{ path=[^ ]*/\([^ /]*\) ;.*#\1#p')" in
        podman | docker | nerdctl | conmon | crun | runc | lxc-start | systemd-nspawn)
            echo "コンテナのため"
            return 0
            ;;
    esac
    for dependent in $(dependents "$1"); do
        if unwanted_dependent "$dependent" && timeout 30 systemctl is-active --quiet -- "$dependent"; then
            echo "$dependent も再起動されるため"
            return 0
        fi
    done
    return 1
}

config_ok() {
    path="$(unit_property ExecStart | sed -n 's/^{ path=\([^ ]*\) ; .*/\1/p')"
    argv="$(unit_property ExecStart | sed -n 's/^{ path=[^ ]* ; argv\[\]=\(.*\) ; ignore_errors=.*/\1/p')"
    [ -x "$path" ] || return 0
    flags=""
    action="-t"
    case "${path##*/}" in
        nginx | openresty) flags="-c -p" ;;
        php-fpm*) flags="-y --fpm-config -c --php-ini" ;;
        sshd) flags="-f" ;;
        httpd | apache2) flags="-f -d" ;;
        apachectl | apache2ctl) action="configtest" ;;
        *) return 0 ;;
    esac
    case "$1:$action" in
        *@*:configtest) return 0 ;;
    esac
    set --
    previous=""
    set -f
    for word in $argv; do
        if [ -n "$previous" ]; then
            case "$word" in
                *'$'*) set +f; return 0 ;;
            esac
            set -- "$@" "$previous" "$word"
            previous=""
            continue
        fi
        for flag in $flags; do
            case "$word" in
                "$flag") previous="$word" ;;
                --*"="*) [ "${word%%=*}" != "$flag" ] || set -- "$@" "$word" ;;
                --*) ;;
                "$flag"*) set -- "$@" "$word" ;;
            esac
        done
    done
    set +f
    if [ "$path" = "/usr/sbin/httpd" ] && [ "$#" = "0" ] && [ -x /usr/sbin/apachectl ]; then
        path="/usr/sbin/apachectl"
        action="configtest"
    fi
    supervise 1 timeout -k 5 60 "$path" "$@" "$action"
    [ "$CMD_RC" = "0" ]
}

restart_service() {
    supervise 0 timeout -k 5 "$SERVICE_LIMIT" systemctl restart -- "$1"
    restart_rc="$CMD_RC"
    nap "$SERVICE_SETTLE"
    [ "$restart_rc" = "0" ] && timeout 30 systemctl is-active --quiet -- "$1"
}

put_stale() {
    {
        grep -Fx -f "$WORK/service_names" "$WORK/stale"
        grep -Fvx -f "$WORK/service_names" "$WORK/stale"
    } | put run.services
}

restart_services() {
    : > "$WORK/restarted"
    : > "$WORK/failed"
    services_until=$(($(now) + SERVICES_LIMIT))
    for name in $(head -n "$MAX_SERVICES" "$WORK/services"); do
        [ "$STOPPED" = "0" ] || break
        if [ "$(now)" -ge "$services_until" ]; then
            note "時間の上限を超えたため、残りのサービスは再起動しません"
            break
        fi
        timeout 30 systemctl show -- "$name" > "$WORK/unit" 2>/dev/null
        if reason="$(keep_reason "$name")"; then
            note "$name は再起動しません（$reason）"
            continue
        fi
        if ! config_ok "$name"; then
            [ "$STOPPED" = "0" ] || break
            note "$name は、設定の確認に失敗したため、再起動しません"
            printf '%s\n' "$name" >> "$WORK/failed"
            continue
        fi
        note "$name を再起動します"
        if restart_service "$name" || { [ "$restart_rc" != "124" ] && [ "$STOPPED" = "0" ] && restart_service "$name"; }; then
            printf '%s\n' "$name" >> "$WORK/restarted"
        else
            note "$name を再起動できませんでした"
            printf '%s\n' "$name" >> "$WORK/failed"
        fi
    done

    : > "$WORK/running"
    while IFS= read -r name; do
        if timeout 30 systemctl is-active --quiet -- "$name"; then
            printf '%s\n' "$name" >> "$WORK/running"
        else
            note "$name は、再起動の後に止まりました"
            printf '%s\n' "$name" >> "$WORK/failed"
        fi
    done < "$WORK/restarted"
    stale_services > "$WORK/stale" || grep -Fvx -f "$WORK/running" "$WORK/all" > "$WORK/stale"
    put_stale
    put run.services_restarted < "$WORK/running"
    put run.services_failed < "$WORK/failed"
    if [ -s "$WORK/failed" ] && [ -z "$WARNING" ]; then
        WARNING="service_restart_failed"
    fi
}

restart_selected() {
    wait_packages || return
    REBOOT_REQUIRED="$(reboot_required)"
    if ! stale_services > "$WORK/all"; then
        ERROR="services_unreadable"
        return
    fi
    sort -u "$WORK/service_names" | grep -Fvx -f "$WORK/all" > "$WORK/fresh"
    while IFS= read -r name; do
        note "$name は、更新前の古いライブラリを使っていないため、再起動しません"
    done < "$WORK/fresh"
    grep -Fx -f "$WORK/service_names" "$WORK/all" > "$WORK/services"
    restart_services
    [ "$STOPPED" = "0" ] || ERROR="interrupted"
}

save_log() {
    escape="$(printf '\033')"
    tr '\r' '\n' < "$LOG" \
        | sed -E -e "s/$escape\[[0-9;?]*[A-Za-z]//g" \
            -e 's#://[^/[:space:]]+@#://***@#g' \
            -e 's/([?&][^=&[:space:]]*([Tt][Oo][Kk][Ee][Nn]|[Kk][Ee][Yy]|[Pp][Aa][Ss][Ss]|[Ss][Ee][Cc][Rr][Ee][Tt]|[Ss][Ii][Gg])[^=&[:space:]]*=)[^&[:space:]]+/\1***/g' \
        | tr -cd '\n\t -~\200-\377' | cat -s | tail -c "$MAX_LOG" | put run.log
}

finish() {
    FINISHED_AT="$(iso_now)"
    save_log
    save_run "$1"
    RUNNING=0
}

on_exit() {
    if [ "$RUNNING" = "1" ]; then
        ERROR="interrupted"
        finish failed
    fi
    restore_lists 1
    [ -z "$WORK" ] || rm -rf "$WORK"
}

main() {
    if [ -f /etc/debian_version ] && command -v apt-get > /dev/null 2>&1; then
        MANAGER="apt"
    elif command -v dnf > /dev/null 2>&1; then
        MANAGER="dnf"
        if grep -Eqx 'ID="?amzn"?' /etc/os-release && ! [ -e /etc/dnf/vars/releasever ] && ! [ -e /etc/yum/vars/releasever ]; then
            DNF_RELEASE="--releasever=latest"
        fi
    else
        echo "dnf・apt がありません" >&2
        exit 1
    fi
    [ -d "$STATE_DIR" ] || exit 1
    exec 9> "$LOCK_FILE"
    flock -n 9 || exit 0
    WORK="$(mktemp -d "${RUNTIME_DIRECTORY:-/run}/webproxied-agent-os-update.XXXXXX")" || exit 1
    trap on_exit EXIT
    trap 'STOPPED=$((STOPPED + 1))' TERM INT HUP
    LOG="$WORK/log"
    : > "$LOG"
    : > "$WORK/exclude"
    : > "$WORK/service_exclude"
    : > "$WORK/service_names"

    as_agent sh -c '[ -f "$1" ] && ! [ -L "$1" ] && exec dd if="$1" iflag=nofollow,nonblock,fullblock bs="$2" count=1' \
        sh "$REQUEST" "$MAX_REQUEST" > "$WORK/request"
    as_agent rm -f "$REQUEST"
    [ -s "$WORK/request" ] || exit 0

    ID=""
    ACTION=""
    REBOOT=""
    NOT_AFTER=""
    VALID=1
    STARTED_AT=""
    FINISHED_AT=""
    EXIT_CODE=""
    ERROR=""
    WARNING=""
    REBOOT_REQUIRED=""
    if ! parse_request; then
        echo "依頼の形が正しくないため、実行しません" >&2
        exit 0
    fi
    ! seen || exit 0
    if [ "$(requests_today "")" -ge "$MAX_REQUESTS_PER_DAY" ]; then
        echo "24時間の依頼の数が上限を超えたため、実行しません" >&2
        exit 0
    fi

    verdict=""
    if [ "$VALID" = "0" ] || [ "$NOT_AFTER" -gt "$(($(now) + MAX_AHEAD))" ]; then
        verdict="rejected"
        ERROR="invalid_request"
    elif [ "$(now)" -ge "$NOT_AFTER" ]; then
        verdict="expired"
    elif [ "$ACTION" = "upgrade" ] && [ "$(requests_today upgrade)" -ge "$MAX_UPGRADES_PER_DAY" ]; then
        verdict="rejected"
        ERROR="rate_limited"
    elif [ "$ACTION" = "restart_services" ] && [ "$(requests_today restart_services)" -ge "$MAX_RESTARTS_PER_DAY" ]; then
        verdict="rejected"
        ERROR="rate_limited"
    fi
    remember "${verdict:-$ACTION}" || exit 1
    rm -f "$STATE_DIR/run.packages" "$STATE_DIR/run.services" "$STATE_DIR/run.services_restarted" "$STATE_DIR/run.services_failed" "$STATE_DIR/run.log"
    if [ -n "$verdict" ]; then
        finish "$verdict"
        exit 0
    fi

    STARTED_AT="$(iso_now)"
    DEADLINE=$(($(now) + TIME_LIMIT))
    RUNNING=1
    save_run running
    echo "$ACTION を始めます（依頼 $ID）"

    if [ "$ACTION" = "check" ]; then
        if refresh_or_clean; then
            save_available || ERROR="package_manager"
        fi
        REBOOT_REQUIRED="$(reboot_required)"
    elif [ "$ACTION" = "restart_services" ]; then
        restart_selected
    else
        snapshot > "$WORK/before"
        upgrade || true
        snapshot > "$WORK/after"
        changes "$WORK/before" "$WORK/after" | put run.packages
        REBOOT_REQUIRED="$(reboot_required)"
        if stale_services > "$WORK/all"; then
            cat "$WORK/all" > "$WORK/services"
            put run.services < "$WORK/services"
        fi
        if [ "$STOPPED" = "0" ]; then
            if save_available; then
                note_skipped
            else
                note "更新できるパッケージの一覧を、取り直せませんでした"
            fi
        fi
        if [ -z "$ERROR" ] && [ "$REBOOT" = "if_needed" ] && [ "$REBOOT_REQUIRED" != "1" ] && [ "$STOPPED" = "0" ] \
            && [ -f "$STATE_DIR/run.services" ]; then
            restart_services
        fi
    fi

    if [ -n "$ERROR" ]; then
        finish failed
        echo "$ACTION に失敗しました（$ERROR）"
        exit 0
    fi
    if [ "$ACTION" != "upgrade" ] || [ "$REBOOT" != "if_needed" ] || [ "$REBOOT_REQUIRED" != "1" ] || [ "$STOPPED" != "0" ]; then
        finish succeeded
        echo "$ACTION が終わりました"
        exit 0
    fi
    finish rebooting
    echo "更新が終わりました。${REBOOT_DELAY}秒後に再起動します"
    nap "$REBOOT_DELAY"
    [ "$STOPPED" = "0" ] || exit 0
    systemctl reboot
}

case "${1:-}" in
    version) echo "helper=$HELPER_VERSION units=$UNITS_VERSION" ;;
    "") main ;;
    *) exit 2 ;;
esac
