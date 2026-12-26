# Changelog

All notable changes to this project are documented here. The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

For emby-mcp, the "public API" is the set of tool names, their arguments, the prompts and the configuration variables. Renaming or removing any of these is a breaking change.

## [Unreleased]

## [0.2.0] - 2026-12-26

This release stops the raw API tool from deleting media files, hides more secrets, and asks you to confirm deletes. It has **breaking changes**: see Changed below. emby-mcp still has 34 tools (17 read, 15 write and 2 delete) and 6 prompts.

If you've enabled the raw API tool and use the [audit log](docs/configuration.md#audit-log), check old logs for user passwords, profile PINs and Emby API keys before you share them, and change any that others could have read.

### Security

- The raw API tool (`emby_api_request`, off by default) could be made to delete media files, which it should never do. Emby accepts the same path written in other ways, such as `/Items/{Id}/Delete/` or `/Items/{Id}/Delete.json`, and those got past the check. The same went for the requests that need `EMBY_ALLOW_DELETES`, such as `/System/Shutdown/`. If you use this tool, upgrade, or take `raw` out of `EMBY_TOOLSETS`.
- The raw API tool never deletes live TV recordings either, because Emby deletes their files. Changing a user (`POST /Users/{Id}`), signing in as one, resetting a forgotten password and the setup wizard (`/Startup/...`) need `EMBY_ALLOW_DELETES`, like the other changes to users.
- The raw API tool only sends `POST` and `DELETE` to paths of plain letters, digits and punctuation, because Emby may ignore invisible characters that would get a path past the checks.
- The raw API tool refuses to send `[redacted]` to Emby. Changing an object it had returned and sending it back replaced the real password or key.
- The audit log no longer includes the passwords in a request that changes one or signs in, profile PINs, or API keys in a path or a link. The raw API tool hides them in its results and dry runs too.

### Added

- The audit log records `asked_user` for a call that asked you to confirm and `declined` when you said no, and `confirmed_by` (`user`, or `argument` for `confirm: true`) when a confirmed change went ahead.

### Changed

- **Breaking:** `emby_delete_collection`, `emby_delete_playlist` and a `replace_all` refresh with `emby_refresh_item` now ask you to confirm through your MCP client (elicitation), saying what will be lost. Where the client can ask, `confirm: true` no longer goes ahead by itself, so an unattended client that supports elicitation must answer the question. The answer counts once, only for that exact call, and expires after 10 minutes. It works over stdio, and over HTTP for clients on MCP protocol 2026-07-28 or later. Other clients need `confirm: true`, as before.
- Dry runs of these tools no longer need `confirm: true`.
- The website and docs moved to [mcp.mattoddie.dev/emby](https://mcp.mattoddie.dev/emby/), next to the other MCP servers. The old address, emby-mcp.mattoddie.dev, redirects there.

### Fixed

- `emby_rename_tag` keeps the old tag on an item when adding the new one fails, and no longer reports success then. If only the letter case changes, the old spelling has to go first, so the result says when an item ended up with neither. Failures are listed under `failed`, and the result says when it lists only the first 100 changed items.
- Tools that take a title now only accept the exact one, in any letter case. That was already documented, except for `emby_get_item`, which took part of a title if only one item matched. Before, "Classics" matched "Christmas Classics" if nothing else did, so the wrong item could be edited or the wrong collection deleted.
- When a change gets no clear answer from Emby (a timeout, a dropped connection or a server error), the error says it may have been made and to check first.
- `emby_set_played` with `played: false` works on a series or season that's only partly watched.
- `emby_create_collection` says so when it can't set the description, and `emby_create_playlist` counts a repeated item once.
- `emby_add_tags` and `emby_remove_tags` list failed items first, so a long list doesn't leave them out.

## [0.1.4] - 2026-12-12

A patch release with Go 1.27.5's security fixes and an MCP Go SDK fix for integer arguments. emby-mcp still has 34 tools (17 read, 15 write and 2 delete) and 6 prompts.

### Fixed

- Integer arguments written as `3.0` or `1e2` are accepted again. Updated the official MCP Go SDK to 1.9.1, which fixes this regression from 1.9.0.

### Security

- Built with Go 1.27.5, which fixes five vulnerabilities in the standard library's `net/http`, `encoding/json` and media type parsing (GO-2026-7037, GO-2026-7038, GO-2026-7049, GO-2026-7051 and GO-2026-7052).

## [0.1.3] - 2026-12-06

A maintenance release with updated dependencies. emby-mcp still has 34 tools (17 read, 15 write and 2 delete) and 6 prompts.

### Changed

- Updated the official MCP Go SDK to 1.9.0. It now checks a prompt's required arguments itself, so leaving one out gets the SDK's error message.
- The Docker image is built with the latest Go 1.27 image.

## [0.1.2] - 2026-12-03

A maintenance release with updated Docker build and base images. emby-mcp still has 34 tools (17 read, 15 write and 2 delete) and 6 prompts.

### Changed

- The Docker image is built with the latest Go 1.27 image, on the latest `gcr.io/distroless/static-debian13` base image.

## [0.1.1] - 2026-11-27

### Fixed

- Tools that take item IDs now find collections and playlists too. Emby leaves collections out of an ID lookup unless the request names them, so `emby_add_tags` and `emby_remove_tags` reported a collection as not found, and the collection, playlist and watched-state tools couldn't use one.

## [0.1.0] - 2026-11-27

First release, tested against Emby Server 4.10.2. emby-mcp has 34 tools in 7 toolsets (17 read, 15 write and 2 delete) and 6 prompts.

### Added

- MCP server for Emby media servers, using Emby's documented REST API with an API key (`EMBY_URL`, `EMBY_API_KEY`), and toolsets `library`, `metadata`, `collections`, `playlists`, `users`, `server` and `raw`.
- Read tools for the server and its libraries, a search with filters for text, type, library, genres, tags (or `untagged`), years, ratings, people, studios, watched state, favourites and missing metadata, item details, the tags, genres, studios, ratings and years in use (with counts), similar items, recently added, continue watching, collections, playlists, users, what's playing now, the activity log and scheduled tasks.
- Curation tools, behind `EMBY_ALLOW_WRITES`: add and remove tags on up to 500 items per call, rename or merge a tag, edit an item's metadata and lock fields against refreshes, refresh metadata (a "replace all" refresh needs `confirm: true`), create and change collections and playlists, mark items watched or unwatched and add or remove favourites per user, scan libraries and run scheduled tasks.
- `emby_delete_collection` and `emby_delete_playlist`, behind `EMBY_ALLOW_DELETES` as well. They delete only the collection or playlist, never media files, and need `confirm: true`.
- Saving an item checks it was read in full first, and reports values that went missing and cast or crew that Emby linked to a different person with the same name.
- `dry_run: true` on every tool that changes something, returning the first request it would send, the current state, the fields that would change and the full plan.
- Six built-in prompts: `library_report`, `tag_library`, `build_collection`, `suggest_collections`, `movie_night` and `tidy_metadata`.
- `emby_api_request` (toolset `raw`, off unless listed) for any API path: `GET` only without writes, and `EMBY_ALLOW_DELETES` needed for deletes, server restarts and changes to users, API keys, plugins, library folders and the server configuration. It never deletes library items, since Emby would delete their files. Secrets are redacted from its output.
- `EMBY_USER` to choose whose watched state and favourites the tools use, `EMBY_DENY_TOOLS` to drop single tools, `EMBY_AUDIT_LOG` to record every change as JSON Lines, and `EMBY_TIMEOUT_MS`.
- https to Emby verified against the system's certificate authorities, with `EMBY_TLS_FINGERPRINT` to pin a self-signed certificate, `EMBY_CA_FILE` for your own CA, and `EMBY_VERIFY_SSL`. Redirects are never followed, so the API key can't be sent elsewhere.
- Streamable HTTP (stateless) and stdio transports, with bearer-token auth and a `Host` and `Origin` allow-list for HTTP.
- `serve`, `check`, `healthcheck` and `version` commands. `check` tests the connection and the API key and shows the server, the user the tools act as, the libraries and the item counts.
- `_FILE` variants of every variable for Docker secrets.
- Multi-arch distroless Docker image (`linux/amd64`, `linux/arm64`) that keeps no state, published to GHCR with SBOM and provenance attestation, Claude Desktop extension bundles (`.mcpb`), release binaries for macOS, Linux and Windows, a Homebrew formula (`mattoddie/tap/emby-mcp`) and a listing in the MCP Registry.
- An in-memory mock Emby for tests, and documentation including a tool reference generated from the code.

[Unreleased]: https://github.com/mattoddie/emby-mcp/compare/v0.2.0...HEAD
[0.2.0]: https://github.com/mattoddie/emby-mcp/compare/v0.1.4...v0.2.0
[0.1.4]: https://github.com/mattoddie/emby-mcp/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/mattoddie/emby-mcp/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/mattoddie/emby-mcp/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/mattoddie/emby-mcp/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/mattoddie/emby-mcp/releases/tag/v0.1.0
