# Quay team setup

`deploy/quay-setup/quay-all-orgs-setup.sh` gives one Quay login read access to
every organisation the proxy serves. It is a helper: everything it does can be
done by hand in the Quay web console.

- [Why it is needed](#why-it-is-needed)
- [What it does](#what-it-does)
- [Before you run it](#before-you-run-it)
- [Run it](#run-it)
- [Check the result](#check-the-result)
- [When to run it again](#when-to-run-it-again)
- [Troubleshooting](#troubleshooting)

![The script creates a read team in every organisation and adds the read login to it](diagrams/quay-setup.svg)

## Why it is needed

The proxy holds no credentials. It passes the login from the node's pull
secret to Quay, and Quay decides what that login may pull. A virtual name
resolves to several organisations, so **the one login in the pull secret must
be able to read every organisation listed in `config.json`**.

Three things about Quay make that easy to get wrong:

| Quay behaviour | What goes wrong without the setup |
|---|---|
| A new organisation gives access to its owners only | The read login cannot pull from an organisation you have just created for a new version |
| Quay answers "not found" for a repository a login cannot read | A missing permission looks exactly like a missing image. The proxy moves on to the next organisation, so nodes quietly pull the older version, or fail with "manifest unknown" |
| A default permission applies only to repositories created after it | An organisation that was mirrored into before the team existed still has repositories the read login cannot see |

With one organisation per version, this has to be right every time a version
is added. The script makes it one command, and it is safe to repeat.

## What it does

In each organisation, through the Quay API:

| Step | Action | API call |
|---|---|---|
| 1 | Creates a team named `readers` with the `member` role | `PUT /api/v1/organization/ORG/team/readers` |
| 2 | Adds the read login to that team, unless it is already a member | `PUT /api/v1/organization/ORG/team/readers/members/USER` |
| 3 | Adds a default permission so that repositories created later give `readers` read access, unless one is already there | `POST /api/v1/organization/ORG/prototypes` |
| 4 | Gives `readers` read access on every repository that already exists | `PUT /api/v1/repository/ORG/REPO/permissions/team/readers` |

It does not create organisations, users or repositories, it never removes a
permission, and it grants read access only.

## Before you run it

| You need | Notes |
|---|---|
| `bash`, `curl`, `grep`, `sed` | Nothing else. No Python and no `jq` |
| The organisations | Create them first, in the Quay console or with `oc-mirror` |
| The read login | An existing Quay user or robot account. Its name is the first argument |
| An OAuth access token | See below. A password, an encrypted password or an application token does not work with the API |

Create the token in the Quay console. It can only be created there:

1. Open an organisation you own, then **Applications**.
2. Create an application (any name), open it, then **Generate Token**.
3. Tick **Administer Organization** and **Administer Repositories**. Also tick
   **Read User Information** if you want the script to find your
   organisations by itself.
4. **Generate Access Token**, authorise it, and copy the token. It is shown
   once.

The token acts as the user who generated it, across every organisation that
user administers, not only the one the application was created in. Treat it
like a password and delete the application when you are done.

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

The script lists the organisations and asks before it changes anything.

| Setting | Effect |
|---|---|
| `QUAY` | Registry URL, with `https://` and the port if it has one |
| `TOKEN` | The OAuth access token |
| `SKIP="org-a org-b"` | Leaves those organisations out |
| `YES=1` | Skips the confirmation, for use in a pipeline |

It prints one line per API call with the HTTP status, and the number of
existing repositories it updated in each organisation. It exits 1 and names
the organisations that failed if any call was refused.

## Check the result

Prove the read login against Quay itself, not through the proxy (the proxy's
login check accepts anything):

```bash
skopeo list-tags --creds 'READ_USER:PASSWORD' \
  docker://quay.apps.example.com/redhat-operators-4.21/SOME/REPO
```

A tag list means the login can read that organisation. Then pull the same
repository through the proxy by its virtual name.

## When to run it again

| Event | Run it? |
|---|---|
| A new organisation for a new version | Yes, for that organisation, before the first pull |
| New repositories mirrored into an organisation that already has the team | No. The default permission covers them |
| The read login changes | Yes, with the new login. Remove the old one from the teams yourself |
| An organisation is retired | No. Deleting the organisation removes its team |

## Troubleshooting

| Symptom | Cause |
|---|---|
| `Could not list organizations` | The token has no **Read User Information** scope. Add it, or name the organisations on the command line |
| `401` or `invalid_token` on every call | `TOKEN` is not an OAuth access token, or it was copied with a line break |
| `403` on the team or prototypes calls | The token's user is not an owner of that organisation, or **Administer Organization** was not ticked |
| `403` on the repository permission calls | **Administer Repositories** was not ticked |
| `404` on the member call | The read login does not exist in Quay. A robot account is named `ORG+NAME` |
| A message about a CSRF token | A password or application token was used where the OAuth access token is needed |
| Pulls still answer "not found" afterwards | Check `config.json` names the organisation exactly, then run the check above against that organisation |
