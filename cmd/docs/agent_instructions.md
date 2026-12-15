# Astropods Agent Development Guide

To view the CLI help (installation, quick start, commands) in the terminal, run **`ast docs help`**.

## Quick Start

Build an agent with [Mastra](https://mastra.ai) and connect it to the Astropods messaging with a single call:

```typescript
import { Agent } from "@mastra/core/agent";
import { serve } from "@astropods/adapter-mastra";

const agent = new Agent({
  name: "My Agent",
  model: "anthropic/claude-sonnet-4-5",
  instructions: "You are a helpful assistant.",
});

serve(agent);
```

The adapter connects to the messaging service, registers the agent, and handles incoming messages. Run with `ast project start`.

You don't need to use Mastra, and can choose a different agent framework. In that case, implement the `AgentAdapter` interface from `@astropods/adapter-core` and call `serve(adapter)` explicitly, or use the `@astropods/messaging` SDK directly. The Mastra adapter is the reference implementation.

## Adding Tools

Mastra tools work out of the box. The adapter surfaces them in the playground and sends status updates as tools execute.

```typescript
import { Agent } from "@mastra/core/agent";
import { createTool } from "@mastra/core/tools";
import { z } from "zod";
import { serve } from "@astropods/adapter-mastra";

const weatherTool = createTool({
  id: "weather",
  description: "Get the current weather for a location",
  inputSchema: z.object({ location: z.string() }),
  outputSchema: z.object({ weather: z.string() }),
  execute: async ({ location }) => {
    const res = await fetch(`https://wttr.in/${location}?format=3`);
    return { weather: await res.text() };
  },
});

const agent = new Agent({
  name: "Weather Agent",
  model: "anthropic/claude-sonnet-4-5",
  instructions: "Use the weather tool to answer questions about weather.",
  tools: { weatherTool },
});

serve(agent);
```

## Connecting to OAuth-protected MCP servers

Mastra's `MCPClient` can pull tools from remote MCP servers. Most hosted MCP servers require **OAuth 2.1** (dynamic client registration + PKCE), which `@mastra/mcp` handles via `MCPOAuthClientProvider`.

The one piece you must get right on a deployed agent is the **redirect URI**: the OAuth provider sends the user's browser there with the authorization code, so it has to be a URL that resolves back to *your* agent. Locally that's `http://localhost:<port>`; in production it's your agent's public URL — which the platform injects as `ASTRO_EXTERNAL_AGENT_URL`.

```typescript
import { MCPClient, MCPOAuthClientProvider } from "@mastra/mcp";

// Forge the redirect from the platform-injected public URL when deployed,
// and fall back to localhost in dev. ASTRO_EXTERNAL_AGENT_URL is only present
// when the agent exposes an endpoint (see below).
const CALLBACK_PATH = "/oauth/callback";
const redirectUrl =
  process.env.OAUTH_REDIRECT_URL ??
  (process.env.ASTRO_EXTERNAL_AGENT_URL
    ? `${process.env.ASTRO_EXTERNAL_AGENT_URL.replace(/\/+$/, "")}${CALLBACK_PATH}`
    : `http://localhost:${process.env.PORT ?? 8808}${CALLBACK_PATH}`);

const provider = new MCPOAuthClientProvider({
  redirectUrl,
  clientMetadata: {
    client_name: "My Agent",
    redirect_uris: [redirectUrl],
    grant_types: ["authorization_code", "refresh_token"],
    response_types: ["code"],
    token_endpoint_auth_method: "none", // public client + PKCE
  },
  // Persist tokens so they survive restarts (the prod FS is read-only — back
  // this with Redis from a `knowledge` store; use a file only in local dev).
  storage: myOAuthStorage,
});

const mcp = new MCPClient({
  servers: {
    myServer: { url: new URL("https://mcp.example.com/mcp"), authProvider: provider },
  },
});

const agent = new Agent({
  name: "My Agent",
  model: "anthropic/claude-sonnet-4-5",
  instructions: "Answer questions using the connected tools.",
  tools: await mcp.listTools(),
});

serve(agent);
```

**To make the redirect reachable on a deployed agent**, the agent must serve the callback on its public ingress:

1. Declare a frontend so the platform provisions a public host and injects `ASTRO_EXTERNAL_AGENT_URL`:

   ```yaml
   agent:
     interfaces:
       frontend: true    # gets a public host + injects ASTRO_EXTERNAL_AGENT_URL, sets PORT=80
       messaging: true   # keep the chat interface
   ```

2. Serve the callback path on the injected `PORT` (80 in production). Binding `:80` needs root, so do **not** drop to a non-root `USER` in your Dockerfile, and `EXPOSE 80`.
3. Persist OAuth tokens in a writable store (Redis via a `knowledge` entry) — the production filesystem is read-only, so a file-based token store is lost on restart.

Without an exposed endpoint, `ASTRO_EXTERNAL_AGENT_URL` is unset and the redirect falls back to localhost; the browser still shows the `?code=...`, so you can complete the flow by pasting the code back to the agent instead of relying on an automatic redirect.

Gotchas with hosted MCP servers:

- **Resource indicator (RFC 8707).** Some authorization servers reject the path-form resource their own metadata advertises and only accept the origin. If you hit `invalid_target`, pin the origin via the provider's `validateResourceURL` hook.
- **Stale client registration.** A client registered under one `redirect_uri` (e.g. localhost) is rejected with `Invalid redirect_uri` if reused under another. Clear stored OAuth data before a fresh connect so a new registration uses the current `redirect_uri`.

## Environment Variables

Variables you need to run your agent, such as your API keys:

| Variable            | Description                         |
| ------------------- | ----------------------------------- |
| `ANTHROPIC_API_KEY` | Required for the examples (Claude). |

Run `ast project configure` to set them. `ast project start` injects them into the agent container.

The platform also auto-injects these variables into the agent container that you don't configure yourself. **All of them are deployed-environment only** — `ast project start` injects your configured variables plus `GRPC_SERVER_ADDR` and `AGENT_FILES_DIR`, and nothing below. Read them with a fallback so the agent boots the same way locally:

| Variable                      | Purpose                                                                                        |
| ----------------------------- | ---------------------------------------------------------------------------------------------- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | OTLP HTTP endpoint for agent telemetry (see below).                                            |
| `ASTRO_AGENT_NAME`            | Agent name; use as OpenTelemetry `service.name` (fall back to a literal, e.g. `?? "agent"`).   |
| `ASTRO_AGENT_BUILD`           | Build hash; use as OpenTelemetry `service.version` (fall back to a literal, e.g. `?? "dev"`).  |
| `ASTRO_AGENT_ID`              | Deployment ID of the running agent.                                                            |
| `ASTRO_EXTERNAL_AGENT_URL`    | The agent's **public** HTTPS URL, e.g. `https://<host>`. Injected only when the agent exposes an endpoint (`agent.interfaces.frontend: true`) and a public host resolves. Use it to build absolute callback/webhook URLs that point back at your agent — see [OAuth-protected MCP servers](#connecting-to-oauth-protected-mcp-servers). |
| `ASTRO_EXT_URL_<NAME>`        | The public HTTPS URL of one exposed port in `agent.ports`, e.g. `ASTRO_EXT_URL_HOOKS`. Injected for each port that sets `expose: true` and has a public host. An exposed port that is not the frontend is open to the internet with no sign-in. |
| `ASTRO_AGENT_URL` / `ASTRO_AGENT_HOST` | Cluster-internal service URL / host. Reachable from other components in the deployment, **not** from the public internet. Injected only when the agent has a port. |

> `ast project start` does not run a collector locally, so `OTEL_EXPORTER_OTLP_ENDPOINT` is absent during local dev. Guard your instrumentation setup on the env var so your agent boots cleanly in both environments.

> `ASTRO_EXTERNAL_AGENT_URL` is likewise absent during local dev and on messaging-only agents (no exposed endpoint). Always provide a localhost fallback.

## Instrumentation

Astropods agents send OpenTelemetry traces to `OTEL_EXPORTER_OTLP_ENDPOINT`, which the platform routes to a per-account observability backend. Tracing the LLM calls, tools, and agent steps lets you see token usage, costs, and tool behavior in one place.

Prefer a first-party adapter for your framework: `serve()` auto-wires OpenTelemetry when `OTEL_EXPORTER_OTLP_ENDPOINT` is set, so the same code traces in production and stays silent in local dev. When no adapter fits your stack, emit manual spans using the [OpenTelemetry GenAI semantic conventions](https://opentelemetry.io/docs/specs/semconv/gen-ai/) or [OpenInference conventions](https://github.com/Arize-ai/openinference).

### Available adapters

- `@astropods/adapter-mastra` (TypeScript) — Mastra. Tracing auto-wired by `serve()`.
- `@astropods/adapter-ai-sdk` (TypeScript) — Vercel AI SDK (`ai >= 6.0.0`). `astroTelemetry()` + `serve()`.
- `@astropods/adapter-claude-agent-sdk` (TypeScript) — Claude Agent SDK drop-in; `query()` instrumented.
- `@astropods/adapter-core` (TypeScript) — any framework without a first-party adapter. Manual OTEL (see below).
- `astropods-adapter-core` (Python 3.10+) — any framework without a first-party adapter. Manual OTEL (see below).

Each framework adapter also connects your agent to Astropods messaging — the same `serve()` call registers the agent and wires observability. The `*-core` packages are for frameworks without a first-party adapter; pair them with the manual OpenTelemetry setup below.

### Mastra

`@astropods/adapter-mastra` — the same package used in the Quick Start above — auto-wires OpenTelemetry when `OTEL_EXPORTER_OTLP_ENDPOINT` is set. Calling `serve(agent)` registers the agent and configures observability in the same step. The agent's `name` is sent as `service.name`; no additional setup is required. Requires `@mastra/core >= 1.63.0`.

If your project constructs its own `Mastra` instance, `serve()` registers Astro's OpenTelemetry observability alongside any existing observability instances on that Mastra.

### Vercel AI SDK (`ai`)

`@astropods/adapter-ai-sdk` exports two functions: `astroTelemetry()` for OpenTelemetry routing and `serve()` for messaging. Use them together or apart. Targets `ai >= 6.0.0`.

```bash
bun add @astropods/adapter-ai-sdk
```

Spread `astroTelemetry()` into the agent's `experimental_telemetry`. The helper returns `{ isEnabled: true, tracer }` when `OTEL_EXPORTER_OTLP_ENDPOINT` is set (deployed) and `{ isEnabled: false }` when unset (local). It hands the tracer to the agent and does not modify the OpenTelemetry global.

```typescript
import { Experimental_Agent as Agent } from "ai";
import { openai } from "@ai-sdk/openai";
import { serve, astroTelemetry } from "@astropods/adapter-ai-sdk";

const instructions = "You are a helpful assistant.";

const agent = new Agent({
  model: openai("gpt-4o"),
  instructions,
  experimental_telemetry: astroTelemetry(),
});

serve(agent, { name: "My Agent", instructions });
```

Skip `serve()` when your own framework serves the agent. Spans still land in the dashboard. If you use `serve()`, pass `instructions` through so they show up in the playground; the AI SDK `Agent` interface exposes no `instructions` field on the instance.

### Claude Agent SDK (`@anthropic-ai/claude-agent-sdk`)

Use `@astropods/adapter-claude-agent-sdk` as a drop-in replacement for `@anthropic-ai/claude-agent-sdk`. It re-exports the entire SDK surface with `query()` instrumented for OpenTelemetry, so `query()` calls, sub-agent steps, tool calls, and model invocations flow into the dashboard automatically.

```bash
bun add @astropods/adapter-claude-agent-sdk
```

Remove any direct dependency on `@anthropic-ai/claude-agent-sdk` and retarget existing imports:

```typescript
import { query, tool, AbortError, type SDKMessage } from "@astropods/adapter-claude-agent-sdk";
```

The full SDK surface is re-exported unchanged; only `query()` is wrapped. The adapter tracks `@anthropic-ai/claude-agent-sdk ^0.3.142` — patches and minors within that range are supported.

### Manual setup (Node.js)

For Node.js stacks without a dedicated adapter, wire up the OpenTelemetry SDK directly.

```bash
bun add @opentelemetry/sdk-node @opentelemetry/exporter-trace-otlp-http \
        @opentelemetry/resources @opentelemetry/semantic-conventions
```

Initialize the SDK at the entry point of your agent, before any other imports you want traced:

```typescript
import { NodeSDK } from "@opentelemetry/sdk-node";
import { OTLPTraceExporter } from "@opentelemetry/exporter-trace-otlp-http";
import { resourceFromAttributes } from "@opentelemetry/resources";
import {
  ATTR_SERVICE_NAME,
  ATTR_SERVICE_VERSION,
} from "@opentelemetry/semantic-conventions";

if (process.env.OTEL_EXPORTER_OTLP_ENDPOINT) {
  new NodeSDK({
    resource: resourceFromAttributes({
      [ATTR_SERVICE_NAME]: process.env.ASTRO_AGENT_NAME ?? "agent",
      [ATTR_SERVICE_VERSION]: process.env.ASTRO_AGENT_BUILD ?? "dev",
    }),
    traceExporter: new OTLPTraceExporter({
      url: `${process.env.OTEL_EXPORTER_OTLP_ENDPOINT}/v1/traces`,
    }),
  }).start();
}
```

With the SDK running, emit spans with the standard OpenTelemetry tracing API or attach auto-instrumentation packages for HTTP, fetch, and other off-the-shelf coverage.

### Raw Anthropic / OpenAI SDKs

The standard `@anthropic-ai/sdk` and `openai` packages make direct HTTP calls and work with HTTP-level auto-instrumentation. Use OpenInference (`@arizeai/openinference-instrumentation-{anthropic,openai}`) or Traceloop (`@traceloop/instrumentation-{anthropic,openai}`).

## Project Structure

```
├── agent/index.ts      # Main agent entry point
├── astropods.yml       # Spec (schema: https://astropods.com/schema/package.json)
├── Dockerfile          # Agent container
├── package.json

```

You can optionally add ingestion pipelines. Add an `ingestion/` directory with `Dockerfile` and `index.ts`, then declare each pipeline in `astropods.yml`:

```
├── agent/index.ts
├── ingestion/
│   ├── Dockerfile      # Ingestion container build
│   └── index.ts        # Ingestion entry point

├── astropods.yml       # Add ingestion entries with container.build and trigger
├── Dockerfile
├── package.json
└── .env
```

Example `astropods.yml` ingestion entry:

```yaml
ingestion:
  sync:
    container:
      build:
        context: .
        dockerfile: ingestion/Dockerfile
    trigger:
      type: startup   # or schedule, manual, webhook
```

## Knowledge Stores

Knowledge entries define sidecar databases for your agent. Use built-in providers for zero-config setup, or bring your own container image.

### Built-in providers

```yaml
knowledge:
  vectors:
    provider: qdrant

  cache:
    provider: redis

  db:
    provider: postgres
```

Available providers: `qdrant` (vector search), `redis` (key-value), `postgres` (relational + pgvector), `neo4j` (graph). Provider-mode entries always get a persistent volume — the provider defines its own data path. To get an ephemeral store, use a custom container without a `volume`.

Each provider injects connection env vars into the agent: `{PROVIDER}_HOST`, `{PROVIDER}_PORT`, `{PROVIDER}_URL` (e.g. `POSTGRES_HOST`, `POSTGRES_PORT`, `POSTGRES_URL`).

**Connecting from your agent:** the platform generates a random password and a platform-managed user for each postgres deployment, then injects all five credentials into the agent container via secrets: `POSTGRES_HOST`, `POSTGRES_PORT`, `POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_DB`. Always read all five from env vars — never hardcode user or password:

```typescript
const pool = new Pool({
  host: process.env.POSTGRES_HOST ?? 'localhost',
  port: parseInt(process.env.POSTGRES_PORT ?? '5432'),
  database: process.env.POSTGRES_DB ?? 'postgres',
  user: process.env.POSTGRES_USER ?? 'postgres',
  password: process.env.POSTGRES_PASSWORD ?? 'postgres',
});
```

> **Note:** `POSTGRES_URL` is also injected but may not work reliably with all client libraries. Prefer the individual env vars above.

### Custom containers

Use any Docker image as a knowledge store:

```yaml
knowledge:
  db:
    container:
      image: pgvector/pgvector:pg17
      port: 5432
      volume: /var/lib/postgresql/data
    inputs:
      - name: POSTGRES_DB
        datatype: string
        default: my_db
        description: Database name
      - name: POSTGRES_USER
        datatype: string
        default: postgres
      - name: POSTGRES_PASSWORD
        datatype: string
        secret: true
        description: Database superuser password
```

- `volume` — where to mount persistent data inside the container. Setting `volume` makes the entry persistent (a PVC is provisioned on deploy and a named volume in local dev). Omit `volume` for an ephemeral store.
- `inputs` — values injected into the container at runtime. Set via `ast project configure` or defaults. Use `secret: true` for passwords and keys (requires `ast project configure` before starting).

Custom containers inject `KNOWLEDGE_{UPPER(name)}_HOST` and `KNOWLEDGE_{UPPER(name)}_PORT` into the agent (e.g. `KNOWLEDGE_DB_HOST`, `KNOWLEDGE_DB_PORT`).

## Frontend Agents

Some agents serve their own web UI rather than (or in addition to) the messaging protocol. Declare this in `astropods.yml` and make the container listen on the frontend port.

### `astropods.yml`

```yaml
spec: blueprint/v1
name: my-frontend-agent

agent:
  build:
    context: .
    dockerfile: Dockerfile
  interfaces:
    frontend: true    # agent serves its own UI
    messaging: false  # no messaging sidecar
  ports:
    web: { port: 3000, expose: true }   # the frontend port; omit for the default http: 80
    admin: 9000                         # internal: reachable inside the deployment only
```

**Critical:** `interfaces` MUST be nested under `agent:`. Placing it at the top level of the spec is silently ignored — the frontend will not be routed.

The frontend port is the one exposed `agent.ports` entry, or `http: 80` when none is declared. The platform sets `PORT` to it and injects `ASTRO_PORT_<NAME>` for every port, in local dev and in production. Bind to `PORT`. An exposed port on an agent without `frontend` is open to the internet with no sign-in. `dev.interfaces.frontend.port` is deprecated: set the port in `agent.ports`.

### Production container requirements

The production container filesystem is **read-only**. Any file or directory your process writes to at startup must be pre-created during the Docker build:

```dockerfile
# Pre-create writable paths before the read-only filesystem is applied
RUN touch ./backend/.env && mkdir -p ./backend/.langgraph_api
```

### Running multiple processes (e.g. Next.js + LangGraph backend)

When your agent packages a frontend and a backend in the same container, use a `start.sh` script to launch both:

```bash
#!/bin/bash
set -e

# Start backend in the background
(cd /app/backend && node_modules/.bin/langgraphjs dev --no-browser --host 0.0.0.0) &

# Start frontend in the foreground (keeps the container alive)
cd /app/frontend && exec node node_modules/.bin/next start
```

```dockerfile
ENV PORT=80
ENV NODE_ENV=production
EXPOSE 80

# Pre-create any files the backend writes at startup
RUN touch ./backend/.env && mkdir -p ./backend/.langgraph_api

COPY start.sh ./
RUN chmod +x start.sh
CMD ["./start.sh"]
```

Key points:
- The frontend must be the foreground process (`exec`) so the container exits when it does.
- Bind the backend to `0.0.0.0` (not `localhost`) so the frontend can reach it on IPv4.
- Server-side code reads `process.env` at runtime so the platform can inject env vars. Next.js `NEXT_PUBLIC_` vars are baked into the client bundle at build time — set them before `npm run build` in the Dockerfile.

## Packages

| Package                     | Purpose                                                              |
| --------------------------- | -------------------------------------------------------------------- |
| `@mastra/core`              | LLM agent with tools and memory                                      |
| `@astropods/adapter-mastra` | Connects Mastra agent to Astropods messaging                         |
| `@astropods/messaging`      | Messaging SDK for direct gRPC connection (when not using an adapter) |

Install: `bun add @mastra/core @astropods/adapter-mastra`

## Development

```bash
ast project start   # Start agent and messaging
ast project logs    # Tail logs
```

Open the chat interface at the address `ast project start` prints (http://localhost:3100 unless another agent already uses it) to chat with your agent. `ast project list` shows every running local agent and its chat address.

## Building on every push

When the project's `origin` remote points at github.com, offer to connect the repository to the blueprint with `ast blueprint connect`. After that, every push to the branch builds a new version on the server, so the user doesn't run `ast push` for each change.

Ask before running it unless the user asked for it. It adds a push webhook to the repository, builds the branch's latest commit right away, and starts a build on every push to the branch.

Run it in the directory that holds `astropods.yml`, once the blueprint exists and the branch is on GitHub. The first `ast push` creates the blueprint. If GitHub isn't authorized for the account yet, the command opens a browser and waits up to 5 minutes for the user to finish, which can outlast a shell timeout. With `--non-interactive`, it prints the authorization link and exits instead: give the user the link, then run the command again. Full reference: https://docs.astropods.com/cli/blueprint.md

## Deploy on Astropods button

A project on GitHub can carry a **Deploy on Astropods** button in its `README.md`. Anyone who clicks it deploys an agent from the repository in their own Astropods account.

Offer the button only when `git remote get-url origin` points at github.com, and ask before adding it unless the user asked for it. On a public repository it invites anyone to deploy the agent, which is the author's call.

Put it directly under the README's H1, on one line: `[![Deploy on Astropods](<image>)](<link>)`.

- `<image>`: use this URL exactly, so the button shows the current artwork:
  `https://raw.githubusercontent.com/astropods/agents/latest/assets/deploy-button.svg`
- `<link>`: `https://astropods.com/deploy?repo=<owner>/<repo>&path=<path>`
  - `repo`: `<owner>/<repo>` from the `origin` remote, without `.git`.
  - `path`: the directory that holds `astropods.yml`, relative to the repository root. Leave out `&path=` when it's at the root.

The link builds from the default branch, so it works once `astropods.yml` is pushed there. Visitors deploy the author's blueprint only when it is public and connected to the repository through GitHub, for example with `ast blueprint connect`. A blueprint published only with `ast blueprint push` isn't found. Full reference: https://docs.astropods.com/deploy-button.md
