---
title: MCP
description: "Give agents tools from any MCP server over stdio or Streamable HTTP, sign in with OAuth, add servers from the built-in catalog, and serve Habakkuk over MCP."
order: 7
---

MCP is short for Model Context Protocol. An MCP server is a program that gives an agent more tools. This page shows you how to connect servers, sign in to hosted ones, add servers from the built-in catalog, and let other MCP clients use Habakkuk.

## Using MCP servers

An agent can use tools from any MCP server. The tools of one server make up the toolset `mcp:<name>`. Each tool is named `mcp__<name>__<tool>`. For example:

```yaml
agents:
  habakkuk:
    toolsets: [core, "mcp:github", "mcp:search"]
mcp_servers:
  github:
    command: github-mcp-server                 # stdio; gets PATH, HOME and env below, nothing else
    args: [stdio]
    env: {GITHUB_PERSONAL_ACCESS_TOKEN: GITHUB_TOKEN}   # child variable: variable in env or .env
    risk: network                              # read | write | network | exec (default network)
    approve: [create_pull_request]             # always ask before these
  search:
    url: https://mcp.example.com/mcp           # Streamable HTTP
    headers: {Authorization: SEARCH_MCP_AUTH}  # header: variable holding its value
    allow: [web_search]                        # expose only these tools
    timeout: 60s                               # per call (default 120s)
  linear:
    url: https://mcp.linear.app/mcp
    auth: oauth                                # sign in once: hk mcp login linear
```

Run `hk mcp` to connect to each server and list its status and tools. A server that's down doesn't hold up startup. Its tools report it as unavailable, and they recover once it comes back.

- **Risk.** Each server has one `risk` that covers all its tools. The default is `network`, which `workspace` mode allows without asking. Any tool you list in `approve` is treated as `exec`, so below `full` it always needs approval. With `allow`, only the tools you name are exposed.
- **Isolation.** A stdio server gets `PATH`, `HOME` and the variables in its `env` map. It doesn't get the rest of Habakkuk's environment. For secrets, `env` and `headers` hold the name of a variable, so the secret itself isn't stored. A server that takes its key on the command line or in its address can name a variable in its command, an argument or the URL as `${NAME}`, for example `args: ["--token", "${SHOP_TOKEN}"]`, or `url: ${SHOP_URL}` for an address kept whole in `.env`. `hk doctor` reports any that are missing.
- **Outside content.** Results from MCP tools taint the turn, the same way web pages do.
- **Many tools.** If MCP servers add more tools than `tool_search_over` (default 60), the agent doesn't see them all at once. It finds them with [tool search](index.md#tool-search).

For naming, reconnects and results, see [Architecture: MCP](../reference/architecture.md#mcp).

## OAuth sign-in

Some hosted servers use the MCP authorization flow. Give those `auth: oauth` in the config, then sign in:

```bash
hk mcp login linear             # opens the sign-in page; -device uses the device flow
hk mcp logout linear
```

`hk mcp login NAME` first registers Habakkuk with the server's authorization server. Then it opens the sign-in page. If there's no browser, it uses the device flow when the server offers it. It keeps the tokens in `auth.json` and refreshes them as needed. Some servers need a registered app. The settings `client_id`, `client_secret_env`, `scopes` and `callback_port` are there for those.

## People's own accounts

By default a server has one login: yours, from `hk mcp login`. Every call the agent makes to it uses that login, whoever asked. When the agent works for several people, that means a teammate's request reaches the service as you. For a hosted server that uses OAuth, you can make each person sign in with their own account instead:

```yaml
mcp_servers:
  linear:
    url: https://mcp.linear.app/mcp
    auth: oauth
    accounts: person            # agent (default): one login for everyone; person: each person's own
    guests: true                # let guests use it with their own account (default false)
http:
  public_url: https://habakkuk.example.com   # where people's sign-ins come back
```

`accounts: person` needs `url` and `auth: oauth`. `guests` needs `accounts: person`.

**Who uses whose account.** A call uses the account of the person whose message the turn answers:

- **You**, and anyone Habakkuk treats as you (listed by id in `allow_from`, paired, the CLI, the TUI, the dashboard), use your login from `hk mcp login NAME`, as before.
- **Guests**, people let in by `allow_from: ["*"]`, can use the server only when it has `guests: true`, and then only with their own account. Their calls still go through the guest rules: a server with `risk: exec`, or a tool listed in `approve`, is refused to them like any other risky call. See [Strangers never get them](../deploy/security.md#strangers-never-get-them).
- **Nobody's own request**: a schedule, a board card, a webhook, a background follow-up, a task from another agent over A2A, or a task delegated to a sub-agent never uses anyone's account on such a server, yours included. The call returns an error saying the connection works only on a person's own request. Keep a separate server with the default `accounts: agent` for work that runs on its own.

A sub-agent is refused too, even when the person who asked is waiting for it. It may be another agent, with connections of its own, so the main agent makes these calls itself.

The model sees the server's usual tools. The account is chosen for each call, and each person gets a session of their own with the server, closed after 10 minutes without use.

**Signing in.** When someone without a connection makes a request that needs one, the call fails and the agent is told they have to connect. Habakkuk sends them a sign-in link itself, never through the agent, so the link stays out of the conversation:

- In a one-to-one chat, the link arrives in that chat.
- In a group, Habakkuk opens a direct message with them where the platform and the bot can (Slack, Telegram once they have started a chat with the bot, Discord). Otherwise nothing is posted, and the agent tells them to message it directly and send `/connect NAME`.

The link works once, for 10 minutes, and only for the person it was made for. After they sign in, the browser comes back to `<public_url>/oauth/callback`, they get a note in the same one-to-one chat, and when a chat request was waiting, the agent gets a message there saying the connection is ready and carries on.

The callback needs `http.public_url`, the address the internet reaches `hk serve` at (a reverse proxy or a tunnel). Without one, Habakkuk uses the device flow when the server offers it: the person gets a page and a code to enter instead of a link. When neither is possible, they're told the owner has to set it up. `hk doctor` checks this. Servers that need a registered app (`client_id`) need `<public_url>/oauth/callback` registered as a redirect URI. The others register Habakkuk themselves.

**Chat commands.** People manage their own connections in a one-to-one chat with the agent. In a group, these only say to use a direct message.

| Command | What it does |
|---|---|
| `/connect NAME` | Sends you a sign-in link for `NAME` |
| `/disconnect NAME` | Forgets your sign-in, and revokes it when the server supports revocation |
| `/connections` | Lists what you have connected, and what you could |

You manage everyone's from the command line:

```bash
hk mcp people linear                       # who has connected, when, and when it was last used
hk mcp disconnect linear -person KEY       # forget one person's sign-in and revoke it
```

**Storage.** People's tokens are kept in `$HABAKKUK_HOME/mcp-people.json`, apart from your own in `auth.json`, by agent, server and person, with mode `0600`, and refreshed like yours. Sign-ins in progress wait there too, until they're used or expire. Tokens never appear in conversations, logs, events, tool results or memory.

## The catalog

```bash
hk mcp catalog [QUERY]                # well-known MCP servers Habakkuk can add
hk mcp add NAME [param=value]         # add one to config.yaml
```

The catalog is a list of well-known MCP servers, and it's built into the binary. It has GitHub, GitLab, Linear, Notion, Slack, Google Drive, Stripe, Sentry, Supabase, PostgreSQL, SQLite, the filesystem, fetch, git, Brave Search, Exa, Tavily, Firecrawl, Playwright, Puppeteer, Figma, Atlassian, Cloudflare, Vercel, Railway, MongoDB, Hugging Face and more. Each entry says how the server runs, which variables it needs and which programs it expects on `PATH`. The catalog lists only servers published by their vendor or by the MCP project. The MCP project's archived reference servers are marked.

`hk mcp add NAME [param=value ...]` adds the server to the end of `mcp_servers` in `config.yaml`. Here's how it behaves:

- Habakkuk edits the file as text, so its comments and layout stay as they were. The exception is a flow-style `mcp_servers: {}`, which is rewritten through the YAML tree. The result has to load, and the previous file is kept as `config.yaml.bak`.
- Some entries have placeholders, and you fill them in as parameters. For example, `hk mcp add filesystem dir=~/Documents` or `hk mcp add sqlite db=~/data/app.db`. Use `-name` to store the server under another name.
- When it's done, Habakkuk tells you which variables to put in `.env` and which programs the server needs on `PATH`. It also tells you to add `mcp:NAME` to an agent's toolsets.

A [plugin](plugins.md) can bring MCP servers too.

## Habakkuk as an MCP server

Habakkuk can be an MCP server itself. That lets other MCP clients talk to your agents:

```bash
hk mcp serve                # MCP on stdio
```

```yaml
mcp_server:
  http: true                # also serve Streamable HTTP at /mcp (needs the http section; same token)
  allow_send: false         # true exposes habakkuk_send, which posts a message to any configured chat
```

Clients get the tools `habakkuk_ask(agent?, message, session?)`, `habakkuk_sessions_list`, `habakkuk_session_read`, `habakkuk_board_create`, `habakkuk_board_list` and `habakkuk_schedules_list`. When `allow_send` is on, they also get `habakkuk_send(account, conversation, text)`. Every ask runs as an ordinary turn job.
