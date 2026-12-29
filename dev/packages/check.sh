#!/bin/sh
# Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
# SPDX-License-Identifier: AGPL-3.0-only
#
# Installs, starts, upgrades and removes a PullCue package on the machine
# it runs on, and fails at the first thing that is not as the install pages
# say. It runs as root, on a machine with a running systemd and nothing of
# PullCue on it, such as a fresh CI runner or a container. The packages
# workflow runs it.
#
#   dev/packages/check.sh <older package> <newer package>
#
# Both are .deb files or both are .rpm files, of different versions. The
# older one is installed and started, then the newer one is installed over
# it, then the package is removed, and a .deb is also purged. The user, the
# configuration and the data must outlive both.
set -eu

old=$1
new=$2

step() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

case "$old" in
*.deb) kind=deb ;;
*.rpm) kind=rpm ;;
*) fail "$old is neither a .deb nor an .rpm" ;;
esac

install_package() {
	case "$kind" in
	deb) DEBIAN_FRONTEND=noninteractive apt-get install -y "$(realpath "$1")" ;;
	rpm) dnf install -y "$(realpath "$1")" ;;
	esac
}

# Waits up to 60 seconds for /healthz on port 8080 to answer 200.
wait_healthy() {
	i=0
	until [ "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8080/healthz)" = 200 ]; do
		i=$((i + 1))
		if [ "$i" -ge 60 ]; then
			journalctl -u pullcue --no-pager | tail -n 50 >&2
			fail "/healthz did not answer 200 within 60 seconds"
		fi
		sleep 1
	done
}

owner_and_mode() { stat -c '%U:%G %a' "$1"; }

# Fails unless the user, the configuration and the data are all there.
check_left() {
	[ -f /etc/pullcue/settings.env ] || fail "settings.env was removed"
	[ -f /etc/pullcue/secrets.env ] || fail "secrets.env was removed"
	[ -f /var/lib/pullcue/pullcue.db ] || fail "pullcue.db was removed"
	getent passwd pullcue >/dev/null || fail "the pullcue user was removed"
}

step "Install $old"
install_package "$old"
[ -x /usr/bin/pullcue ] || fail "/usr/bin/pullcue is missing"
old_version=$(/usr/bin/pullcue --version)
echo "pullcue --version: $old_version"
getent passwd pullcue >/dev/null || fail "the pullcue user is missing"
[ -f /usr/lib/systemd/system/pullcue.service ] || fail "the systemd unit is missing"
[ "$(owner_and_mode /var/lib/pullcue)" = "pullcue:pullcue 750" ] ||
	fail "/var/lib/pullcue is $(owner_and_mode /var/lib/pullcue), not pullcue:pullcue 750"
[ "$(owner_and_mode /etc/pullcue)" = "root:root 755" ] ||
	fail "/etc/pullcue is $(owner_and_mode /etc/pullcue), not root:root 755"
if systemctl is-enabled --quiet pullcue; then fail "the install enabled the service"; fi
if systemctl is-active --quiet pullcue; then fail "the install started the service"; fi

step "Write the configuration as the install page does"
cat >/etc/pullcue/settings.env <<CONF
PULLCUE_BASE_URL=https://pullcue.example.com
PULLCUE_GITHUB_OWNER=example-org
CONF
echo "PULLCUE_SETUP_TOKEN=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')" >/etc/pullcue/secrets.env
chown pullcue: /etc/pullcue/secrets.env
chmod 600 /etc/pullcue/secrets.env

step "Start the service"
systemctl enable --now pullcue
wait_healthy
systemctl is-active --quiet pullcue || fail "the service is not active"
code=$(curl -s -o /tmp/pullcue-setup.html -w '%{http_code}' http://127.0.0.1:8080/setup)
[ "$code" = 200 ] || fail "/setup answered $code, not 200"
grep -q 'Set up PullCue' /tmp/pullcue-setup.html || fail "/setup is not the setup page"
journalctl -u pullcue --no-pager | grep 'in setup mode' | grep -q 'setup_page=https://pullcue.example.com/setup' ||
	fail "the log does not say 'in setup mode' with the setup page's address"
[ "$(stat -c %U /var/lib/pullcue/pullcue.db)" = pullcue ] || fail "pullcue.db is missing or not owned by pullcue"
old_pid=$(systemctl show -p MainPID --value pullcue)
echo "running as process $old_pid"
config_sum=$(cat /etc/pullcue/settings.env /etc/pullcue/secrets.env | cksum)

step "Keep restarting while PullCue exits, and recover without help"
[ "$(systemctl show -p StartLimitIntervalUSec --value pullcue)" = 0 ] || fail "the unit limits how often the service is started"
mv /etc/pullcue/settings.env /etc/pullcue/settings.env.away
systemctl restart pullcue
i=0
# systemd gives up after five quick starts unless the unit says otherwise.
until [ "$(systemctl show -p NRestarts --value pullcue)" -ge 7 ]; do
	i=$((i + 1))
	[ "$i" -lt 90 ] || fail "the service is not being restarted: $(systemctl show -p ActiveState,NRestarts pullcue | tr '\n' ' ')"
	sleep 1
done
mv /etc/pullcue/settings.env.away /etc/pullcue/settings.env
wait_healthy
old_pid=$(systemctl show -p MainPID --value pullcue)

step "Upgrade to $new"
install_package "$new"
new_version=$(/usr/bin/pullcue --version)
echo "pullcue --version: $new_version"
[ "$new_version" != "$old_version" ] || fail "the version did not change"
systemctl is-enabled --quiet pullcue || fail "the upgrade disabled the service"
wait_healthy
new_pid=$(systemctl show -p MainPID --value pullcue)
[ "$new_pid" != "$old_pid" ] || fail "the upgrade did not restart the service"
journalctl -u pullcue --no-pager | grep -q "version=$new_version" ||
	fail "the running service did not log version $new_version"
[ "$(cat /etc/pullcue/settings.env /etc/pullcue/secrets.env | cksum)" = "$config_sum" ] ||
	fail "the upgrade changed the configuration"

step "Remove the package"
case "$kind" in
deb) DEBIAN_FRONTEND=noninteractive apt-get remove -y pullcue ;;
rpm) dnf remove -y pullcue ;;
esac
if systemctl is-active --quiet pullcue; then fail "the service is still running"; fi
[ ! -e /usr/bin/pullcue ] || fail "/usr/bin/pullcue is still there"
[ ! -e /usr/lib/systemd/system/pullcue.service ] || fail "the systemd unit is still there"
# -L, because a link left behind points at the removed unit.
[ ! -L /etc/systemd/system/multi-user.target.wants/pullcue.service ] ||
	fail "the removal did not disable the service"
check_left

if [ "$kind" = deb ]; then
	step "Purge the package"
	DEBIAN_FRONTEND=noninteractive apt-get purge -y pullcue
	if dpkg-query -W -f='${db:Status-Status}' pullcue 2>/dev/null | grep -qv not-installed; then
		fail "dpkg still lists pullcue"
	fi
	check_left
fi

step "All checks passed"
