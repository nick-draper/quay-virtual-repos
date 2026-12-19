# Quay team setup

`deploy/quay-setup/quay-all-orgs-setup.sh` gives one Quay login read access to
every organisation (org) the proxy serves. It is a helper: everything it does can be
done by hand in the Quay web console.

- [Why it is needed](#why-it-is-needed)
- [What it does](#what-it-does)
- [Before you run it](#before-you-run-it)
- [Which Quay secret goes where](#which-quay-secret-goes-where)
- [Create the orgs through the API](#create-the-orgs-through-the-api)
- [Run it](#run-it)
- [Check the result](#check-the-result)
- [When to run it again](#when-to-run-it-again)
- [Troubleshooting](#troubleshooting)

![The script creates a read team in every organisation and adds the read login to it](diagrams/quay-setup.svg)

## Why it is needed

The proxy holds no credentials. It passes the login from the node's pull
secret to Quay, and Quay decides what that login may pull. A virtual name
resolves to several orgs, so **the one login in the pull secret must
be able to read every org listed in `config.json`**.

Three things about Quay make that easy to get wrong:

| Quay behaviour | What goes wrong without the setup |
|---|---|
| A new org gives access to its owners only | The read login cannot pull from an org you have just created for a new version |
| Quay answers "not found" for a repository a login cannot read | A missing permission looks exactly like a missing image. The proxy moves on to the next org, so nodes quietly pull the older version, or fail with "manifest unknown" |
| A default permission applies only to repositories created after it | An org that was mirrored into before the team existed still has repositories the read login cannot see |

With one org per version, this has to be right every time a version
is added. The script makes it one command, and it is safe to repeat.

## What it does

In each org, through the Quay API:

| Step | Action | API call |
|---|---|---|
| 1 | Creates a team named `readers` with the `member` role | `PUT /api/v1/organization/ORG/team/readers` |
| 2 | Adds the read login to that team, unless it is already a member | `PUT /api/v1/organization/ORG/team/readers/members/USER` |
| 3 | Adds a default permission so that repositories created later give `readers` read access, unless one is already there | `POST /api/v1/organization/ORG/prototypes` |
| 4 | Gives `readers` read access on every repository that already exists | `PUT /api/v1/repository/ORG/REPO/permissions/team/readers` |

It does not create orgs, users or repositories, it never removes a
permission, and it grants read access only.

## Before you run it

| You need | Notes |
|---|---|
| `bash`, `curl`, `grep`, `sed` | Nothing else. No Python and no `jq` |
| The orgs | Create them first, in the Quay console or [through the API](#create-the-orgs-through-the-api). Quay does not create an org on a push unless `CREATE_NAMESPACE_ON_PUSH` is set: the push fails with `authentication required` |
| The read login | An existing Quay user or robot account. Its name is the first argument. On a Quay that signs users in through OIDC, the user must have signed in once before it exists in Quay |
| An OAuth access token | See below. A password, an encrypted password or an application token does not work with the API |

Create the token in the Quay console. It can only be created there:

1. Open an org you own, then **Applications**.
2. Create an application (any name), open it, then **Generate Token**.
3. Tick **Administer Organization** and **Administer Repositories**. Also tick
   **Read User Information** if you want the script to find your
   orgs by itself, and **Administer User** if the same token should create
   orgs through the API.
4. **Generate Access Token**, authorise it, and copy the token. It is shown
   once.

The token acts as the user who generated it, across every org that
user administers, not only the one the application was created in. Treat it
like a password and delete the application when you are done.

The scopes of a token are fixed when it is generated. If one is missing,
generate a new token from the same application with all the boxes ticked.
Check a token before you use it. The answer must show your user name, and
the call itself needs the **Read User Information** scope:

```bash
curl -s -H "Authorization: Bearer $TOKEN" $QUAY/api/v1/user/ | grep -o '"username": *"[^"]*"'
```

## Which Quay secret goes where

Quay has several kinds of secret, and they are not interchangeable. Most of
the errors in [troubleshooting](#troubleshooting) come from using one where
another is needed.

| Kind | Made where | User name to give | Works for |
|---|---|---|---|
| Account password | The account itself. An account that signs in through OIDC has none | the account name | The web console. Push and pull too, unless Quay requires encrypted passwords |
| Encrypted password | Account Settings, **Generate Encrypted Password**. Needs an account password | the account name | Push and pull |
| Application token | Account Settings, **Create Application Token** | the literal `$app` | Push and pull, as that account, in every org it can reach. Survives a password change and can be revoked by itself |
| Robot account token | An org's **Robot Accounts** tab | `ORG+NAME` | Push and pull, in the repositories of that org |
| OAuth access token | An org's **Applications** tab, as above | none: sent as `Authorization: Bearer` | The API under `/api/v1`. It is the only kind the API accepts |

For the pull secret entry of the proxy, which has to read every org of every
virtual repo with one login, use an application token of the read account.
Keep `$app` in single quotes, or write `"\$app:$TOKEN"` inside double quotes,
so the shell does not expand it.

There is a second reason to prefer a token. On a Quay that keeps its own
passwords (`AUTHENTICATION_TYPE: Database`), after a failed login with an
account name and a password (plain or encrypted), Quay refuses every login
with that account name and a password for a short time, the right password
included. It answers `429` with the text `Too many login attempts`. The time
is half a second after one failure and about doubles with each further
failure in a row: 1.5, 3.5, 7.5, 15.5 seconds and so on. A good password
login or a password change clears the count. So one client that keeps
sending an old password can keep the account closed to everything else that
uses its password. A login with an application token or a robot token is
not counted and not refused in this way. This was read in the Quay 3.12
source (`data/model/user.py`, `util/backoff.py`); check it on your version
before you rely on it.

## Create the orgs through the API

Any signed-in user may create an org and becomes its owner, unless Quay
restricts that to superusers. With an OAuth access token that has the
**Administer User** scope, this creates every org listed in `orgs.txt` that
does not exist yet:

```bash
for ORG in $(grep -v '^#' orgs.txt); do
  code=$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $TOKEN" "$QUAY/api/v1/organization/$ORG")
  if [ "$code" = 200 ]; then echo "exists $ORG"; continue; fi
  code=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d "{\"name\":\"$ORG\"}" "$QUAY/api/v1/organization/")
  echo "create $ORG -> $code"
done
```

`201` means created. Add `"email"` to the body if your Quay has mailing
turned on. To take the list from the proxy config:
`jq -r '.virtualRepos[][]' config.json | sort -u > orgs.txt`.

## Run it

```bash
export QUAY=https://quay.apps.example.com
export TOKEN='the OAuth access token'

# every organisation the token's user belongs to
deploy/quay-setup/quay-all-orgs-setup.sh READ_USER

# only these organisations
deploy/quay-setup/quay-all-orgs-setup.sh READ_USER redhat-operators-4.20 redhat-operators-4.21

# one organisation per line in a file (blank lines and # comments are ignored)
deploy/quay-setup/quay-all-orgs-setup.sh READ_USER -f orgs.txt
```

The script lists the orgs and asks before it changes anything.

| Setting | Effect |
|---|---|
| `QUAY` | Registry URL, with `https://` and the port if it has one |
| `TOKEN` | The OAuth access token |
| `SKIP="org-a org-b"` | Leaves those orgs out |
| `YES=1` | Skips the confirmation, for use in a pipeline |

It prints one line per API call with the HTTP status, and the number of
existing repositories it updated in each org. It exits 1 and names
the orgs that failed if any call was refused.

## Check the result

Prove the read login against Quay itself first, so that a failure points at
Quay and not at the proxy:

```bash
skopeo list-tags --creds 'READ_USER:PASSWORD' \
  docker://quay.apps.example.com/redhat-operators-4.21/SOME/REPO
```

A tag list means the login can read that org. Then pull the same
repository through the proxy by its virtual name.

## When to run it again

| Event | Run it? |
|---|---|
| A new org for a new version | Yes, for that org, before the first pull |
| New repositories mirrored into an org that already has the team | No. The default permission covers them |
| The read login changes | Yes, with the new login. Remove the old one from the teams yourself |
| An org is retired | No. Deleting the org removes its team |

## Troubleshooting

| Symptom | Cause |
|---|---|
| `Could not list organizations` | The token has no **Read User Information** scope. Add it, or name the orgs on the command line |
| `401` or `invalid_token` on every call | `TOKEN` is not an OAuth access token, or it was copied with a line break |
| `403` on the team or prototypes calls | The token's user is not an owner of that org, or **Administer Organization** was not ticked |
| `403` on the repository permission calls | **Administer Repositories** was not ticked |
| `403` with `insufficient_scope` for some orgs only | Those orgs do not exist. Quay answers this for an org it does not know. Create them and run the script again |
| `insufficient_scope` when creating an org | The token has no **Administer User** scope |
| `404` on the member call | The read login does not exist in Quay. A robot account is named `ORG+NAME` |
| A message about a CSRF token | A password or application token was used where the OAuth access token is needed |
| `authentication required` on a push into a new org | The org does not exist. Quay does not create an org on a push |
| `unauthorized` on the first push to a new repository, now and then, when many images are copied at once | Parallel layer uploads each ask for a token while Quay is still creating the repository, and some get a token without push. Copy again, or ask for one push token for the repository before copying into it: `curl -s -u USER "$QUAY/v2/auth?service=HOST&scope=repository:ORG/REPO:pull,push" >/dev/null` |
| Pulls still answer "not found" afterwards | Check `config.json` names the org exactly, then run the check above against that org |
