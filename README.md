# RSS aggregator

Self-hosted RSS reader that filters out topics you don't care about, removes duplicates, and groups coverage of the
same story across feeds.

| One row per story | Stories open in the list | Summaries on demand | See what was hidden, and why | Settings | Dark mode |
|---|---|---|---|---|---|
| ![List of unread stories, two of them starred, one combining three articles](docs/reader.png) | ![A story opened between other stories in the list, with coverage from other outlets](docs/expanded.png) | ![A story with a summary above its text, naming the articles it was written from](docs/summary.png) | ![Filtered articles, each with the reason it was hidden](docs/hidden.png) | ![Settings of a feed: short name, order and unsubscribing](docs/settings.png) | ![The same list in dark mode](docs/dark.png) |

<sub>The feeds and articles shown are made up.</sub>

## Features

- **Filtering** by words or regular expressions, for all feeds or just one. Rules look at category tags and link
  sections such as `/sport/` by default, so an article that mentions football in passing stays.
- **De-duplication** of the same article across feeds.
- **Story grouping** that runs locally, with no AI service.
- **Reader** made for phones. Stories open in place, and can be starred to keep them or marked unread.
  Swipe a story left to switch between read and unread, or right to star or unstar it. A circle marks unread
  stories, and a star below it starred ones. Swipe the bottom bar and tap a feed's icon to read just that feed, or
  Reader to read them all. The end of the list has the switch between
  unread, starred and all stories. It can be added to the Home Screen like an app.
- **Summaries on demand**, optional. Open a story in ChatGPT with one tap, or have the server write the summary with
  the API of OpenAI or Anthropic. Nothing is sent or billed until you tap.
- **Pull to refresh** in the Home Screen app checks the feeds right away.
- **Offline reading.** Stories and photos are downloaded whenever the app is open. What you read or star offline is
  sent when the connection is back, and never overrides a newer change from another device.
- RSS, Atom and JSON feeds, OPML import and export, and finding a site's feed from its address.
- A single Go binary with an SQLite database.

## Run

With Docker:

    echo "RSS_PASSWORD=choose-a-password" > .env
    docker compose up -d --build

Or with Go 1.26 or later, without a password and reachable from your machine only:

    go run .

Then open http://localhost:8080 and subscribe to feeds, or import an OPML file.

To use it from other devices, put a reverse proxy with HTTPS in front of it. For example, with Caddy:

    rss.example.com {
        reverse_proxy localhost:8080
    }

On an iPhone, open the site in Safari and choose Share, then Add to Home Screen.

## Settings

| Variable | Default | |
|---|---|---|
| `RSS_PASSWORD` | none | Protects your feeds, articles and settings with a login. Only the login page, its static files, `/healthz` and `/summarize/` (see Summaries) stay open. Set it before exposing the port. Changing it logs everyone out. |
| `RSS_ADDR` | `127.0.0.1:8080` | Listen address. The container listens on `:8080`. |
| `RSS_DB` | `data/rss.db` | SQLite file. `/data/rss.db` in the container. |
| `RSS_INTERVAL` | `30m` | Time between fetches of a feed, at least `1m`. |
| `RSS_AI` | the one with a key | Who writes summaries: `openai` or `anthropic` through their API, `chatgpt` in the browser, or `none`. If both APIs have a key, the default is `openai`. |
| `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` | none | API keys, billed separately from ChatGPT and Claude subscriptions. Not needed for `chatgpt`. |
| `RSS_OPENAI_MODEL` | `gpt-6-luna` | |
| `RSS_ANTHROPIC_MODEL` | `claude-opus-5-6` | `claude-haiku-5-5` is much cheaper. |
| `RSS_RETENTION` | `720h` | How long to keep articles that left their feed, at least `24h`. Starred ones are kept until you unsubscribe. |

`compose.yaml` reads `RSS_PASSWORD`, `RSS_PORT` (the port on the host, default 8080) and the settings for summaries from
the environment or `.env`. Run `docker compose up -d` after changing them. Add other settings to `compose.yaml`. The
database is in the `data` volume, which is what to back up.

## How it works

1. **Filter.** "Hide" rules hide matches. "Show only" rules hide everything that matches none of them.
2. **De-duplicate.** Copies in different feeds are the same article if their links match, ignoring tracking
   parameters, or if their titles match within 3 days, ignoring case, punctuation and a site-name suffix. Within one
   feed, both must match. The copy that arrived first is kept.
3. **Group into stories.** Articles from different feeds that share enough distinctive words in the headline and first
   sentences, within 3 days, become one story with at most one article per feed. This is tuned to miss a match rather
   than make a wrong one, and works best in English. A new article makes a story unread again. "Not the same story"
   takes an article out.

Hidden articles stay visible under Settings, Rules, "See what's hidden". Adding or deleting a rule re-evaluates
stored articles.

The newest 200 articles are also published at `/feed.atom`, without grouping, for reader apps that support HTTP basic
auth (any user name).

Feed icons are downloaded from each site by the server and refreshed monthly. In Settings, feeds can be given a short
name for the bar and moved left or right.

### Summaries

With `RSS_AI=chatgpt`, Summarize opens ChatGPT and asks it to summarize a page of this app, `/summarize/` and the story's
number. It needs no key and works without logging in. The page has the full text of the story, downloaded from the
websites. **Anyone can open it without a password**, but only for the story you tapped last, and for an hour. The summary
stays in ChatGPT. On an iPhone it opens in [Firefox Focus](https://www.firefox.com/browsers/mobile/focus/) rather than
in the ChatGPT app, to keep the requests out of the app's history. Without Focus, iOS may show an error; the next tap uses
Safari, where ChatGPT may show an earlier story again.

With `openai` or `anthropic`, the summary appears in the story. The server sends the articles to the provider, and
nothing else. A summary names the outlets it was written from. Outlets that could not be read are listed too, and if
there are no others, there is no summary.

Most feeds send only a teaser, so in both cases the server downloads the articles of the story, up to 6, unless the feed
has at least 200 words. Some sites refuse that, such as those with a paywall. Summaries can be wrong: check the article
before relying on one.

Summaries written by the server are stored, so opening the story again costs nothing, and are part of the offline copy.
Only the first 8,000 words or so of an article are used. To add a provider, implement `Model` in `internal/summary`.

### Offline

Each device keeps the newest 200 unread stories, the newest 50 unread ones of each feed, and the first 50 of Starred and
All, with up to 250 photos. The copy is also used when the server takes over 3 seconds to answer. It is refreshed when
the app is opened or returned to, at most every 10 minutes: iOS does not let web apps download in the background.
Settings shows what is on the device and can turn photos off. Offline reading needs HTTPS, or `localhost`. Logging out
deletes the copy.

## Development

    go test -race ./...

## License

[MIT](LICENSE)
