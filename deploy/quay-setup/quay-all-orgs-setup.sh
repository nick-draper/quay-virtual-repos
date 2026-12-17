#!/usr/bin/env bash
# Set up Quay organizations for the registry proxy: teams, members, default
# permissions and permissions on existing repositories. One file, no other
# script needed. Needs bash, curl, grep, sed. Safe to run again.
#
#   export QUAY=https://mirror.example.com:8443 TOKEN=...
#   ./quay-all-orgs-setup.sh READ_USER WRITE_USER                 # every org the token's user belongs to
#   ./quay-all-orgs-setup.sh READ_USER WRITE_USER org1 org2 ...   # only these orgs
#   ./quay-all-orgs-setup.sh READ_USER WRITE_USER -f orgs.txt     # one org per line
#
# WRITE_USER may be "" (two quotes) to set up the read team only.
# SKIP="org-a org-b" leaves those orgs out. YES=1 skips the confirmation.
set -uo pipefail
: "${QUAY:?set QUAY to the registry URL}" "${TOKEN:?set TOKEN to an OAuth access token}"
READ_USER=${1:?read user}; WRITE_USER=${2-}; shift; shift || true
OUT=$(mktemp); trap 'rm -f "$OUT" "$OUT.r"' EXIT

get() { curl -sS -H "Authorization: Bearer $TOKEN" "$QUAY/api/v1$1"; }
api() { # method path [json]
  local m=$1 p=$2 d=${3:-} code
  code=$(curl -sS -o "$OUT" -w '%{http_code}' -X "$m" \
    -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    ${d:+-d "$d"} "$QUAY/api/v1$p")
  case $code in
    2*) [[ ${QUIET-} == 1 ]] || echo "  $m $p -> $code";;
    *)  echo "  $m $p -> $code"; cat "$OUT"; echo; return 1;;
  esac
}
names() { grep -o '"name": *"[^"]*"' | sed 's/.*: *"//; s/"$//'; }

setup_team() { # org team teamrole user reporole description
  local org=$1 team=$2 trole=$3 user=$4 rrole=$5 desc=$6
  api PUT "/organization/$org/team/$team" "{\"role\":\"$trole\",\"description\":\"$desc\"}" || return 1
  if get "/organization/$org/team/$team/members" | grep "\"name\": *\"$user\"" >/dev/null; then
    echo "  $user already in $team"
  else
    api PUT "/organization/$org/team/$team/members/$user" || return 1
  fi
  if get "/organization/$org/prototypes" | grep "\"name\": *\"$team\"" >/dev/null; then
    echo "  default permission for $team already there"
  else
    api POST "/organization/$org/prototypes" \
      "{\"role\":\"$rrole\",\"delegate\":{\"name\":\"$team\",\"kind\":\"team\"}}" || return 1
  fi
}

setup_org() {
  local org=$1 page="" repo n=0 rc=0
  setup_team "$org" readers member "$READ_USER" read "Pull access for cluster nodes" || return 1
  if [[ -n $WRITE_USER ]]; then
    setup_team "$org" writers creator "$WRITE_USER" write "Push access for the registry sync job" || return 1
  fi
  # Default permissions only cover repositories created from now on, so set
  # the teams on the repositories that already exist.
  while :; do
    get "/repository?namespace=$org${page:+&next_page=$page}" > "$OUT.r"
    for repo in $(names < "$OUT.r"); do
      QUIET=1 api PUT "/repository/$org/$repo/permissions/team/readers" '{"role":"read"}' || rc=1
      if [[ -n $WRITE_USER ]]; then
        QUIET=1 api PUT "/repository/$org/$repo/permissions/team/writers" '{"role":"write"}' || rc=1
      fi
      n=$((n+1))
    done
    page=$(grep -o '"next_page": *"[^"]*"' "$OUT.r" | sed 's/.*: *"//; s/"$//')
    [[ -n $page ]] || break
  done
  echo "  $n existing repositories done"
  return $rc
}

if [[ ${1-} == -f ]]; then
  ORGS=$(grep -v '^[[:space:]]*\(#\|$\)' "${2:?file name after -f}")
elif (( $# > 0 )); then
  ORGS="$*"
else
  # Needs the "Read User Information" scope on the token.
  get "/user/" > "$OUT"
  if ! grep -q '"organizations"' "$OUT"; then
    echo "Could not list organizations. Quay said:" >&2; head -c 400 "$OUT" >&2; echo >&2
    echo "Either add the 'Read User Information' scope to the token, or pass the org names." >&2
    exit 1
  fi
  ORGS=$(tr -d '\n' < "$OUT" | sed 's/.*"organizations": *\[//; s/\].*//' | names | sort -u)
fi

LIST=""
for o in $ORGS; do
  case " ${SKIP-} " in *" $o "*) echo "skipping $o";; *) LIST="$LIST $o";; esac
done
[[ -n $LIST ]] || { echo "no organizations to set up" >&2; exit 1; }

echo "Read user : $READ_USER"
echo "Write user: ${WRITE_USER:-(none)}"
echo "Orgs      :"; for o in $LIST; do echo "  $o"; done
if [[ ${YES-} != 1 ]]; then
  read -r -p "Apply to these organizations? [y/N] " a; [[ $a == y || $a == Y ]] || exit 1
fi

failed=""
for o in $LIST; do
  echo "=== $o"
  setup_org "$o" || failed="$failed $o"
done
if [[ -n $failed ]]; then echo "FAILED:$failed"; exit 1; fi
echo "All organizations done."
