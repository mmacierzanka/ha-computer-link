#!/bin/bash
# Installs, updates and removes the packages: test-packages.sh <service package> <GUI package> <version>
# Nothing pairs the service, so it gets no command that shuts down or locks anything.
if [ "${GITHUB_ACTIONS:-}" != true ] || ! systemd-detect-virt --quiet --container; then
  echo 'Only for a container in GitHub Actions that is thrown away' >&2
  exit 1
fi
set -eEuo pipefail
trap 'echo "::error::line $LINENO: $BASH_COMMAND"; journalctl --no-pager -n 50' ERR

new=("$(realpath "$1")" "$(realpath "$2")")
version=$3
service=ha-computer-linkd.service
state=/var/lib/ha-computer-link
work=$(mktemp -d)

if [[ $1 == *.deb ]]; then
  export DEBIAN_FRONTEND=noninteractive
  old=("$work/daemon.deb" "$work/tray.deb")
  licenses=/usr/share/doc
  # What Debian keeps until the packages are purged.
  kept=(
    /etc/xdg/autostart/io.github.mmacierzanka.ha-computer-link.desktop
    /var/lib/systemd/deb-systemd-helper-enabled/ha-computer-linkd.service.dsh-also
  )
  install_packages() { apt-get install -y --no-install-recommends "$@"; }
  remove_packages() { apt-get remove -y ha-computer-link ha-computer-link-tray; }
  list_files() { dpkg -L "$1"; }
  installed_version() { dpkg-query -W -f '${Version}' "$1"; }
  lower_version() {
    dpkg-deb -R "$1" "$work/files"
    sed -i 's/^Version: .*/Version: 0.0.1/; s/ha-computer-link (= [^)]*)/ha-computer-link (= 0.0.1)/' "$work/files/DEBIAN/control"
    dpkg-deb -b "$work/files" "$2"
    rm -r "$work/files"
  }
else
  old=("$work/daemon.pkg.tar.zst" "$work/tray.pkg.tar.zst")
  licenses=/usr/share/licenses
  kept=()
  install_packages() { pacman -U --noconfirm "$@"; }
  remove_packages() { pacman -R --noconfirm ha-computer-link ha-computer-link-tray; }
  list_files() { pacman -Qql "$1"; }
  installed_version() { pacman -Q "$1" | sed 's/.* //; s/-1$//'; }
  lower_version() {
    mkdir "$work/files"
    bsdtar -xf "$1" -C "$work/files"
    sed -i 's/^pkgver = .*/pkgver = 0.0.1-1/' "$work/files/.PKGINFO"
    (cd "$work/files" && bsdtar -caf "$2" .[A-Z]* [a-z]*)
    rm -r "$work/files"
  }
fi

same() { diff -u <(printf '%s\n' "$1") <(printf '%s\n' "$2"); }
unit() { systemctl show -P "$1" "$service"; }
files_of() { list_files "$1" | while read -r file; do [ -d "$file" ] || echo "$file"; done | grep -v "^$licenses/" | sort; }

check_installed() {
  same "$1 $1" "$(installed_version ha-computer-link) $(installed_version ha-computer-link-tray)"
  same '/usr/bin/ha-computer-linkd
/usr/lib/systemd/system/ha-computer-link-boot-next.socket
/usr/lib/systemd/system/ha-computer-link-boot-next@.service
/usr/lib/systemd/system/ha-computer-linkd.service
/usr/lib/sysusers.d/ha-computer-link.conf
/usr/share/polkit-1/actions/io.github.mmacierzanka.ha-computer-link.policy
/usr/share/polkit-1/rules.d/ha-computer-link.rules' "$(files_of ha-computer-link)"
  same '/etc/xdg/autostart/io.github.mmacierzanka.ha-computer-link.desktop
/usr/bin/ha-computer-link-tray
/usr/share/applications/io.github.mmacierzanka.ha-computer-link.desktop
/usr/share/icons/hicolor/scalable/apps/io.github.mmacierzanka.ha-computer-link.svg
/usr/share/icons/hicolor/symbolic/apps/io.github.mmacierzanka.ha-computer-link-offline-symbolic.svg
/usr/share/icons/hicolor/symbolic/apps/io.github.mmacierzanka.ha-computer-link-symbolic.svg
/usr/share/knotifications6/ha-computer-link.notifyrc' "$(files_of ha-computer-link-tray)"
  grep -q 'The Go Authors' "$licenses/ha-computer-link/copyright"
  same "ha-computer-linkd $version" "$(ha-computer-linkd --version)"
  same "ha-computer-link $version" "$(QT_QPA_PLATFORM=offscreen ha-computer-link-tray --version)"
  getent passwd ha-computer-link | grep '/nologin$'
  systemd-analyze verify /usr/lib/systemd/system/ha-computer-link*
  same no "$(unit NeedDaemonReload)"
  pkaction --action-id io.github.mmacierzanka.ha-computer-link.configure
  pkaction --action-id io.github.mmacierzanka.ha-computer-link.pair
  pkaction --action-id io.github.mmacierzanka.ha-computer-link.cancel-shutdown
  pkaction --action-id io.github.mmacierzanka.ha-computer-link.restart-into
  pkaction --action-id io.github.mmacierzanka.ha-computer-link.restart-into-multiple-sessions
}

check_stopped() { same 'disabled inactive' "$(unit UnitFileState) $(unit ActiveState)"; }

check_running() {
  same 'enabled active' "$(unit UnitFileState) $(unit ActiveState)"
  systemctl is-active ha-computer-link-boot-next.socket
  curl -sS --fail --retry 10 --retry-all-errors --retry-delay 1 --unix-socket /run/ha-computer-link/agent.sock \
    http://localhost/v1/status | grep '"state":"not_paired"'
  # polkit runs since before the installation, so this shows that it doesn't need a restart to read the new rules.
  pkcheck --action-id org.freedesktop.login1.power-off --process "$(unit MainPID)"
}

check_removed() {
  same not-found "$(unit LoadState)"
  same '' "$(pgrep -a ha-computer-link || true)"
  same "$(printf '%s\n' "$@" | sort)" \
    "$(find /etc /run /usr /var/lib -path /var/lib/dpkg -prune -o -name '*ha-computer-link*' -print | sort)"
  getent passwd ha-computer-link
}

systemctl start polkit
lower_version "${new[0]}" "${old[0]}"
lower_version "${new[1]}" "${old[1]}"

echo '== Install'
install_packages "${old[@]}"
check_installed 0.0.1
check_stopped

echo '== Update with the service stopped'
install_packages "${new[@]}"
check_installed "$version"
check_stopped

echo '== Remove with the service stopped'
remove_packages
check_removed "${kept[@]}"

echo '== Update with the service running'
install_packages "${old[@]}"
check_stopped
systemctl enable --now "$service"
check_running
pid=$(unit MainPID)
install_packages "${new[@]}"
check_installed "$version"
check_running
[ "$(unit MainPID)" != "$pid" ]
if [[ $1 == *.deb ]]; then
  kept+=(/var/lib/systemd/deb-systemd-helper-enabled/multi-user.target.wants/ha-computer-linkd.service)
fi

echo '== Remove with the service running'
echo kept > "$state/test"
remove_packages
check_removed "${kept[@]}" "$state"
same kept "$(cat "$state/test")"

echo '== Install again'
install_packages "${new[@]}"
check_installed "$version"
check_stopped
remove_packages

if [[ $1 == *.deb ]]; then
  echo '== Purge'
  apt-get purge -y ha-computer-link ha-computer-link-tray
  check_removed
fi
