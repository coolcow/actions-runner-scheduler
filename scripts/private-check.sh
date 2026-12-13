#!/usr/bin/env bash
# Keeps private data out of the repository: secrets that look like tokens or keys, and words the
# maintainer must never publish (real names, private mail addresses, host names of their own
# network). That second list is private itself, so it is NOT in this repository: it comes from
#   - the environment variable PRIVATE_PATTERNS (CI: a repository secret of the same name), or
#   - the file in PRIVATE_PATTERNS_FILE, default ~/.config/actions-runner-scheduler/private-patterns,
# one extended regular expression per line (case-insensitive; # starts a comment).
#
#   scripts/private-check.sh                 the tracked files, and author and committer of HEAD
#   scripts/private-check.sh staged          the files staged for the next commit (pre-commit hook)
#   scripts/private-check.sh commits RANGE   author, committer and message of every commit in
#                                            RANGE (git log syntax; pre-push hook and CI)
#   scripts/private-check.sh message FILE    a commit message (commit-msg hook)
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

# Shapes of secrets: GitHub tokens, private keys, cloud keys. Test fixtures are shorter.
public_patterns='gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,}|-----BEGIN [A-Z ]*PRIVATE KEY-----|AKIA[0-9A-Z]{16}|xox[abprs]-[A-Za-z0-9-]{20,}'

patterns="$(mktemp)"
trap 'rm -f "$patterns"' EXIT
file="${PRIVATE_PATTERNS_FILE:-$HOME/.config/actions-runner-scheduler/private-patterns}"
{
  printf '%s\n' "${PRIVATE_PATTERNS:-}"
  [ -r "$file" ] && cat "$file"
} | sed -e 's/#.*//' -e 's/[[:space:]]*$//' | grep -v '^$' > "$patterns" || true

found=0
report() { echo "private-check: $1" >&2; found=1; }

# check_text NAME: stdin against both lists; prints where, never what.
check_text() {
  local text
  text="$(cat)"
  grep -qE "$public_patterns" <<<"$text" && report "$1: something that looks like a secret"
  [ -s "$patterns" ] && grep -qiE -f "$patterns" <<<"$text" && report "$1: private words"
  return 0
}

case "${1:-}" in
  commits)
    [ -n "${2:-}" ] || { echo "private-check: commits needs a range" >&2; exit 2; }
    while read -r sha; do
      check_text "commit ${sha:0:12}" < <(git log -1 --format='%an <%ae>%n%cn <%ce>%n%B' "$sha")
    done < <(eval "git rev-list $2")
    [ -s "$patterns" ] || echo "private-check: no private patterns set, only secrets were checked" >&2
    exit "$found"
    ;;
  message)
    check_text "commit message" < <(sed '/^#/d' "${2:?message file}")
    check_text "author (git config user.name / user.email)" < <(git var GIT_AUTHOR_IDENT | sed 's/>.*/>/')
    check_text "committer (git config user.name / user.email)" < <(git var GIT_COMMITTER_IDENT | sed 's/>.*/>/')
    exit "$found"
    ;;
esac

files=()
if [ "${1:-}" = staged ]; then
  mapfile -t files < <(git diff --cached --name-only --diff-filter=ACMR)
else
  mapfile -t files < <(git ls-files)
fi
[ ${#files[@]} -eq 0 ] && exit 0

# grep the files as they are in the index (staged) or the work tree; binary files too, for
# names in image metadata.
grep_files() {
  local args=("$@")
  if [ "${1:-}" = staged ]; then
    args=("${args[@]:1}")
    git grep --cached -naE "${args[@]}" -- "${files[@]}" || true
  else
    git grep -naE "${args[@]}" -- "${files[@]}" || true
  fi
}
mode=()
[ "${1:-}" = staged ] && mode=(staged)

hits="$(grep_files "${mode[@]}" -e "$public_patterns" | grep -v '^scripts/private-check.sh:' || true)"
[ -n "$hits" ] && report "something that looks like a secret:"$'\n'"$(cut -c1-200 <<<"$hits")"

if [ -s "$patterns" ]; then
  hits="$(grep_files "${mode[@]}" -i -f "$patterns")"
  # Print where, never what: the output of CI is public.
  [ -n "$hits" ] && report "private words in:"$'\n'"$(cut -d: -f1,2 <<<"$hits" | sort -u)"
  who="$(git log -1 --format='%an <%ae>%n%cn <%ce>' 2>/dev/null || true)"
  if [ "${1:-}" != staged ] && grep -qiE -f "$patterns" <<<"$who"; then
    report "author or committer of HEAD carries private words (git config user.name / user.email)"
  fi
else
  echo "private-check: no private patterns set, only secrets were checked" >&2
fi
exit "$found"
