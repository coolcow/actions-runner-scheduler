#!/usr/bin/env bash
# Keeps runner containers out of your LAN (docs/threat-model.md T1): rules in Docker's
# DOCKER-USER chain that drop traffic from Docker's bridge networks to private addresses, except
# the addresses you allow (your DNS resolver, a registry, a cache). The internet stays reachable.
#
#   runner-firewall.sh            show the rules it would add, change nothing
#   runner-firewall.sh apply      add them (again; old ones of this script go first)
#   runner-firewall.sh remove     take them away
#
# Run as root on the node. Settings by environment:
#   RUNNER_NETS   source network of the runners (default 172.17.0.0/16, Docker's default bridge,
#                 where the scheduler starts them; check: docker network inspect bridge). Not
#                 the networks of the compose stacks: the scheduler and the overview must still
#                 reach your LAN.
#   ALLOW         space-separated addresses or networks runners may still reach, e.g.
#                 "192.168.1.1 192.168.1.5/32" (your DNS resolver at least, if it is in the LAN)
#   BLOCK         the networks to keep runners out of (default: all private ranges and link-local)
#
# Limits: it covers forwarded traffic, so other machines in your LAN. Services on the node itself
# that listen on 0.0.0.0 are reached through the INPUT chain instead: bind them to 127.0.0.1, as
# the example compose files do. Docker keeps DOCKER-USER across its restarts, but not the rules
# across a reboot: run "apply" from a systemd unit after docker.service, or from cron @reboot.
set -euo pipefail
MODE=${1:-show}
RUNNER_NETS=${RUNNER_NETS:-172.17.0.0/16}
ALLOW=${ALLOW:-}
BLOCK=${BLOCK:-10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 100.64.0.0/10}
TAG="runner-firewall"

rules() {
  # Answers to connections the runners did not open (and replies to theirs) pass.
  echo "-s $RUNNER_NETS -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN"
  for a in $ALLOW; do
    echo "-s $RUNNER_NETS -d $a -j RETURN"
  done
  for b in $BLOCK; do
    # Traffic between containers on the same bridge never reaches FORWARD; this is the LAN.
    echo "-s $RUNNER_NETS -d $b -j DROP"
  done
}

remove() {
  while read -r n; do
    iptables -D DOCKER-USER "$n"
  done < <(iptables -L DOCKER-USER --line-numbers -n | awk -v t="$TAG" '$0 ~ t {print $1}' | sort -rn)
}

case "$MODE" in
  show)
    echo "Would insert into DOCKER-USER, in this order:"
    rules | sed "s/^/  iptables -I DOCKER-USER <n> /; s/$/ -m comment --comment $TAG/"
    ;;
  apply)
    iptables -L DOCKER-USER -n >/dev/null
    remove
    n=1
    while read -r r; do
      # shellcheck disable=SC2086
      iptables -I DOCKER-USER "$n" $r -m comment --comment "$TAG"
      n=$((n + 1))
    done < <(rules)
    iptables -L DOCKER-USER -n --line-numbers
    ;;
  remove)
    remove
    iptables -L DOCKER-USER -n --line-numbers
    ;;
  *) echo "mode: show | apply | remove" >&2; exit 2 ;;
esac
