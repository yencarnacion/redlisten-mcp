# Redlisten MCP and subreddit feeds

Run one Go server on your LAN for Streamable HTTP MCP and ordinary RSS readers. It fetches from Redlisten using a server-side API key. The default subreddit is r/LocalLLaMA.

## Run

Install Go 1.25 or newer, then run these commands on the machine that will serve the feeds.

```sh
git clone https://github.com/yencarnacion/redlisten-mcp.git
cd redlisten-mcp
install -m 600 .env.example .env   # first setup only
nano .env
```

Set the following value in the editor. You can create a key in the [Redlisten dashboard](https://app.redlisten.com/).

```dotenv
REDLISTEN_API_KEY=your-key-here
```

Start the server in the foreground. Press **Ctrl-C** to stop it. The launcher builds the binary and replaces the shell with the server. It also works when called from outside the project directory. An exported `REDLISTEN_API_KEY` takes precedence over `.env`.

```sh
./go.sh
```

By default, the server listens on all interfaces on port 8089. Clients that can reach the port can use the associated Redlisten quota. This configuration is intended for a trusted LAN.

## Subscribe to LocalLLaMA

On the server itself, paste the following address into an RSS reader or polling program.

```text
http://localhost:8089/r/LocalLLaMA/new.rss
```

From another device, replace `localhost` with the server's LAN IP or hostname. A hosted RSS reader needs network access to that address. For example, check the feed from the server with the following command.

```sh
curl -fsS http://localhost:8089/r/LocalLLaMA/new.rss
```

The feed contains the newest posts and uses Atom, like Reddit's original feeds. The server keeps Redlisten's entry IDs, titles, timestamps, links and content. The feed's self link points back to the local subscription URL. Your reader can reuse its normal polling and deduplication logic. It needs only the local URL.

| Feed path | Contents |
| --- | --- |
| `/r/LocalLLaMA/new.rss` | New posts |
| `/r/LocalLLaMA/.rss`, `/r/LocalLLaMA.rss`, `/r/LocalLLaMA/new/.rss` | Aliases for new posts |
| `/r/LocalLLaMA/comments.rss` | New comments |

Replace the subreddit name for other communities. The feed accepts optional `limit` (1–100) and `after` parameters. Your plan may cap the number of entries returned. GET and HEAD are supported, including conditional requests using ETags.

### Polling and quota

```yaml
host: "0.0.0.0"
port: 8089
rss_cache_ttl: 1h
rss_limit: 50
```

Edit `config.yaml` and restart the server with `./go.sh` after changing it. The first reader poll fetches immediately. Later polls for the same subreddit, kind, page and limit share that cached result, including across URL aliases. The first poll after expiry refreshes the feed. The cache holds up to 16 pages in memory and clears on restart.

With one continuously polled feed, the hourly default uses up to 744 successful refreshes and 37,200 returned entries in a 31-day month, assuming no restarts or evictions. Redlisten lists Free at 1,000 requests and 50,000 returned items per month. MCP calls and other feeds also use that allowance. For more timely alerts on a paid plan, set `rss_cache_ttl: 5m` and poll from the reader every five minutes. That schedule uses up to 8,928 refreshes per 31-day month for one feed.

Each refresh is a snapshot. If more posts arrive between successful polls than fit on one page, some can be missed. Choose a refresh interval and page size that match the community's traffic. [Redlisten plans and API limits](https://redlisten.com/docs)

## Connect an MCP client

Select **Streamable HTTP** and enter `http://localhost:8089/mcp`, using the server's LAN IP in place of `localhost` for a remote client. The MCP client needs only this URL.

| Tool | Example arguments | Result |
| --- | --- | --- |
| `latest_posts` | `{"limit": 10}` | Newest posts across Reddit. Optional subreddit. |
| `latest_comments` | `{"subreddit": "LocalLLaMA", "limit": 10}` | Newest comments. Defaults to all of Reddit. |
| `subreddit_feed` | `{}` | Newest LocalLLaMA posts. Set `subreddit` to change communities. |
| `search` | `{"q": "llama.cpp", "subreddit": "LocalLLaMA", "type": "link", "t": "week"}` | Newest matches. Scope, result type and time window are optional. |
| `trends` | `{"q": "llama.cpp", "interval": "day", "days": 7}` | Post and comment counts by bucket. Redlisten requires Pro or higher. |

Listings and search return Redlisten's Reddit-compatible JSON. Pass `data.after` as `after` to get the next page. The trends tool returns the native Redlisten JSON. Upstream errors include the HTTP status and any retry interval. A 401 means the key needs attention. A 403 on trends can indicate a plan restriction. A 429 means to wait for the reported retry interval. [Redlisten API documentation](https://redlisten.com/docs)

## Verify the implementation

```sh
go test -race ./...
go vet ./...
```

The integration tests use the official Go MCP client over HTTP and an isolated Redlisten fixture. They check tool discovery and calls, feed parsing, cache refresh, conditional polling, and upstream errors without spending API quota.
