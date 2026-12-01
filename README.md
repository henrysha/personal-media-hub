# Personal Media Hub

Self-hosted personal and household web/PWA application for discovering movies and TV shows across streaming subscriptions, maintaining a personal library and viewing history, and analyzing subscription costs and value.

## Planned Stack

- **Application**: TypeScript, Next.js (App Router), React
- **Database**: SQLite with Drizzle ORM
- **Catalog**: TMDB API
- **Collection (optional)**: Aside Browser CLI/REPL or Playwright collectors

## Documentation

- [Technical Design Document](docs/personal-media-hub-design.md)

## Configuration & Local Data

- Copy `.env.example` to `.env` when setting up local environment variables (such as `TMDB_READ_TOKEN`).
- Local SQLite databases and import staging files belong under `data/`, which is gitignored.
