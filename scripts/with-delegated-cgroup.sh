#!/bin/sh
# Runs a command on a CI machine where isolated execution has to work: in a
# cgroup whose parent belongs to this user, as a systemd user session has it,
# and with user namespaces allowed. Needs sudo on Linux; elsewhere it only
# runs the command. Not for a computer you use: it changes system settings.
set -eu
if [ "$(uname)" = Linux ]; then
	top=/sys/fs/cgroup
	dir=$top/repochat-ci
	if [ -e /proc/sys/kernel/apparmor_restrict_unprivileged_userns ]; then
		sudo sysctl -q -w kernel.apparmor_restrict_unprivileged_userns=0
	fi
	echo "+cpu +memory +pids" | sudo tee $top/cgroup.subtree_control >/dev/null
	sudo mkdir -p $dir/tests
	echo "+cpu +memory +pids" | sudo tee $dir/cgroup.subtree_control >/dev/null
	sudo chown "$(id -u)" $dir $dir/cgroup.procs
	echo $$ | sudo tee $dir/tests/cgroup.procs >/dev/null
	export REPOCHAT_REQUIRE_SANDBOX=1
fi
exec "$@"
