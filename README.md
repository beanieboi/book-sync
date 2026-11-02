# book-sync

A small ebook server for a household of two. One Go binary serves a shared
EPUB library over OPDS, keeps each user's reading position and read status
over the KOReader sync protocol, and has a minimal web interface for upload
and metadata. Clients are KOReader and CrossPoint on the Xteink.

The design is in `architecture-decisions/book-sync`. The short version: the
file's bytes are the book's identity for sync, so an EPUB may be rewritten
once, at import, and never afterwards. Metadata edits after that live in the
database and show in the catalog, not in the file.

## Configuration

Everything comes from the environment (runtime process contract).

| Variable             | Meaning                                                              |
|----------------------|----------------------------------------------------------------------|
| `PORT`               | Port to listen on, loopback. Default `8080`                           |
| `STATE_DIR`          | Database, books, covers, staging. Default `dev-state`               |
| `ALLOWED_USERS`      | Optional; comma-separated usernames that restrict access further    |
| `OIDC_ISSUER`        | Authentik issuer URL, `https://auth.abwesend.com/application/o/<slug>/` |
| `OIDC_CLIENT_ID`     | Client ID of that application                                        |
| `OIDC_CLIENT_SECRET` | Its client secret                                                    |
| `GOOGLE_BOOKS_KEY`   | Optional; enables Google Books as a metadata source                  |
| `DEV_USER`           | Development only, with no `OIDC_ISSUER`: every browser request runs as this user |

The Authentik provider needs the redirect URI `https://<host>/auth/callback`
and the `openid` and `profile` scopes. Who may log in is the application's
group in Authentik; users are created here on first login, named after the
`preferred_username` claim. `ALLOWED_USERS` is only needed to cut off
somebody's device passwords, which are checked locally, after removing them
from the group.

## Endpoints

| Path       | Purpose                                                  | Auth                       |
|------------|----------------------------------------------------------|----------------------------|
| `/`        | Web interface                                            | OIDC session               |
| `/opds`    | OPDS 1.2 catalog                                         | HTTP Basic, device password |
| `/kosync`  | KOReader sync: `/users/auth`, `/syncs/progress`; CrossPoint clippings: `/api/v1/clippings/{document}` | `x-auth-user`/`x-auth-key` or Basic |

Device passwords are created on the Devices page, one per reader, shown
once. Both clients use the username and a device password.

| Client     | Setting                                                                  |
|------------|--------------------------------------------------------------------------|
| KOReader   | OPDS catalog `<host>/opds`; custom sync server `<host>/kosync`; binary document matching (default) |
| CrossPoint | OPDS server `<host>/opds`; sync URL `<host>/kosync`; Server Type **Other**; Document Matching **Binary**; Send Metadata and Sync Clippings on |

Every CrossPoint Server Type works. They differ in what the device sends:

| Server Type | Progress | Rich position | Title, author, filename | ISBN, ASIN, series | Clippings |
|-------------|----------|---------------|-------------------------|--------------------|-----------|
| KoSync      | yes      | no            | with Send Metadata      | no                 | with Sync Clippings |
| CrossPoint  | yes      | yes           | with Send Metadata      | no                 | with Sync Clippings |
| Other       | yes      | yes           | with Send Metadata      | with Send Metadata | with Sync Clippings |

Rich positions are returned only for the file they came from. Clippings are
shared across a book's aliases and show on the book page. Metadata names
unmatched documents on the Devices page. KOReader has no clippings or rich
positions, and syncs with CrossPoint over the standard fields.

## Development

```
nix develop            # or: mise install
go test ./...
DEV_USER=ben go run ./cmd/book-sync
```

The server then runs on http://127.0.0.1:8080 with state in `./dev-state`.

## Migration from Calibre-Web NextGen

The importer builds a fresh state directory on a workstation from a copy of
the CWNG `/config` and `/library` directories, then the directory is loaded
into the runtime:

```
book-sync import-cwng --config ./config --library ./library --out ./state \
  --users cwuser1=ben,cwuser2=krissi --shelves "cwuser2=Reading list"
ssh apps runtime stop book-sync
tar -C ./state -czf - . | ssh apps runtime state-dir import book-sync --yes --replace
ssh apps runtime start book-sync
```

It copies the files byte for byte, carries over every hash CWNG recorded so
devices keep syncing, resolves CWNG's book-ID documents and 0–100
percentages, and prints a report of what it skipped. Stop CWNG before the
final export, or progress written after it is lost.

## Deployment

A push to `main` runs `.forgejo/workflows/deploy.yaml`, which builds
`nix build .#default` and deploys the closure to the runtime. Secrets are set
with `ssh apps runtime env set book-sync KEY=VALUE`.
