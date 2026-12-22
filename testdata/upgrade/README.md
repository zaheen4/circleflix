# Upgrade fixtures

One committed SQLite database per schema version (`v<N>.db`), seeded
with a tiny representative library (one series with a watched and an
unwatched episode, one movie, one complete and one queued job).
`TestUpgradeFixtures` in `internal/db/upgrade_fixture_test.go`
migrates every fixture to HEAD through the real open path and
asserts the seeded data survives.

Regenerate after adding migration N+1 (fixtures then cover up to N):

```sh
CIRCLEFLIX_WRITE_UPGRADE_FIXTURES=1 go test ./internal/db/ -run TestWriteUpgradeFixtures -count=1
```

The generator applies the embedded migrations to a fresh file at
the current latest version and seeds it; regenerate the whole set
whenever migrations change so each `v<N>.db` truly is version N.
Commit fixtures with the migration that supersedes them.
