# Morgan

Personal finance backend. Design: [docs/design.md](docs/design.md).

## Run locally

Needs Go and Docker (on macOS with Colima: `colima start` first).

```bash
cp .env.example .env   # fill in both values
```
```bash
make db
```
```bash
make run
```

Connect Claude Code:

```bash
claude mcp add --transport http morgan http://127.0.0.1:8080/mcp --header "Authorization: Bearer <your token>"
```

Test email parsing: drop `.eml` files (Gmail → ⋮ → Download message) into
`inbox/`, then `make ingest`.

## Gmail

1. In [Google Cloud Console](https://console.cloud.google.com/), signed in as the
   finance account: create a project, enable the **Gmail API**.
2. **Google Auth Platform**: set up the app (External), then **Audience →
   Publish app**. In "Testing" the login expires every 7 days.
3. **Clients → Create client → Desktop app**, download the JSON and save it as
   `secrets/gmail-client.json`.
4. `make gmail-login`, sign in, allow read-only access.
5. `make app`. New mail is picked up every 5 minutes.

## Test

`make test` runs unit tests. The end-to-end test also needs an empty,
disposable Postgres in `MORGAN_TEST_DATABASE_URL`.
