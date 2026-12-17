#!/usr/bin/env bash
# Needs only bash, curl, grep and sed.
# Set up one Quay organization for the registry proxy: teams, members and
# default permissions. Safe to run again.
#   QUAY=https://mirror.example.com:8443 TOKEN=... \
#   ./quay-org-setup.sh ORG READ_USER [WRITE_USER]
set -euo pipefail
: "${QUAY:?set QUAY to the registry URL}" "${TOKEN:?set TOKEN to an OAuth access token}"
ORG=${1:?org name}; READ_USER=${2:?read user}; WRITE_USER=${3:-}
api() { # method path [json]
  local m=$1 p=$2 d=${3:-}
  local code
  code=$(curl -sS -o /tmp/quay-api.out -w '%{http_code}' -X "$m" \
    -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    ${d:+-d "$d"} "$QUAY/api/v1$p")
  echo "$m $p -> $code"
  case $code in 2*) ;; *) cat /tmp/quay-api.out; echo; return 1;; esac
}
has_default() { # team name -> 0 if a default permission for it already exists
  curl -sS -H "Authorization: Bearer $TOKEN" "$QUAY/api/v1/organization/$ORG/prototypes" \
    | grep "\"name\": *\"$1\"" >/dev/null
}

has_member() { # team user -> 0 if the user is already in the team
  curl -sS -H "Authorization: Bearer $TOKEN" "$QUAY/api/v1/organization/$ORG/team/$1/members" \
    | grep "\"name\": *\"$2\"" >/dev/null
}

# Team readers: members can pull every repository in the org.
api PUT "/organization/$ORG/team/readers" '{"role":"member","description":"Pull access for cluster nodes"}'
has_member readers "$READ_USER" || api PUT "/organization/$ORG/team/readers/members/$READ_USER"
has_default readers || api POST "/organization/$ORG/prototypes" \
  '{"role":"read","delegate":{"name":"readers","kind":"team"}}'

if [[ -n $WRITE_USER ]]; then
  # Team writers: may create repositories and push (the sync job).
  api PUT "/organization/$ORG/team/writers" '{"role":"creator","description":"Push access for the registry sync job"}'
  has_member writers "$WRITE_USER" || api PUT "/organization/$ORG/team/writers/members/$WRITE_USER"
  has_default writers || api POST "/organization/$ORG/prototypes" \
    '{"role":"write","delegate":{"name":"writers","kind":"team"}}'
fi

# Default permissions only apply to repositories created from now on. Give
# the teams access to the repositories that already exist.
names() { grep -o '"name": *"[^"]*"' "$1" | sed 's/.*: *"//; s/"$//'; }
nextp() { grep -o '"next_page": *"[^"]*"' "$1" | sed 's/.*: *"//; s/"$//'; }
page=""
while :; do
  curl -sS -H "Authorization: Bearer $TOKEN" \
    "$QUAY/api/v1/repository?namespace=$ORG${page:+&next_page=$page}" > /tmp/quay-repos.out
  for repo in $(names /tmp/quay-repos.out); do
    api PUT "/repository/$ORG/$repo/permissions/team/readers" '{"role":"read"}' >/dev/null
    [[ -n $WRITE_USER ]] && api PUT "/repository/$ORG/$repo/permissions/team/writers" '{"role":"write"}' >/dev/null
    echo "  permissions set on $ORG/$repo"
  done
  page=$(nextp /tmp/quay-repos.out || true)
  [[ -n $page ]] || break
done
echo "Done: $ORG"
