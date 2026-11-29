# MCP

The API binary serves an MCP endpoint at `https://gymbro.chivtar.dev/mcp`, so
agents can read and edit the training history of the single allowed user.

## Connect

Add `https://gymbro.chivtar.dev/mcp` as a custom connector (claude.ai) or a
remote HTTP MCP server (`claude mcp add --transport http djym https://gymbro.chivtar.dev/mcp`).
The client registers itself, opens the djym password page, and after the
password is entered it receives an access token (a regular 30-day djym session)
and a 90-day rotating refresh token. The password is `MCP_PASSWORD` from the
`app-secrets` secret (`k8s/secrets.yaml` locally, encrypted in
`k8s/secrets.enc.yaml`). The resulting session belongs to the user whose
Telegram identity is `ALLOWED_TELEGRAM_USER_ID`.

`/mcp` accepts only bearer sessions. `/mcp`, `/.well-known/` and `/oauth/` are
routed at the origin root without the `/api` prefix stripping (`k8s/ingress.yaml`).

## Tools

Read: `search_workouts` (date range, type and exercise filters, concise or
detailed output), `exercise_progress` (per-session top set, volume and Epley
e1RM for one exercise, plus a summary), `list_exercises`, `list_programs`.

Write: `create_workout`, `update_workout`, `delete_workout`, `create_program`,
`update_program`, `delete_program`, `replace_exercise`.
