# PostgreSQL catalog totals

This additive deployment is optional. Run it in the application schema after Anchorage 0.10.0 has installed migration 701. Use the role that owns the view. If the application connects under a different role, grant that trusted role SELECT on the view. The view contains totals for all projects and must stay private to the service.

Run these commands from the repository root with the usual PostgreSQL connection environment. Apply the first file once before deploying the new binary.

```sh
psql -X -v ON_ERROR_STOP=1 -f scripts/catalog/up.sql
```

On PostgreSQL each replica checks the view automatically, starting one minute after startup. Set ANCHORAGE_DB_CATALOG_REFRESH_INTERVAL or database.catalog_refresh_interval to change the delay after each check. The default is 1m. Use 0 to disable the worker or a duration of at least 250ms. Short intervals are intended for stress tests. An absent view is skipped. SQLite runs no worker.

The application role needs permission to refresh the view. With a separate read-only application role, disable the worker and schedule `psql -X -v ON_ERROR_STOP=1 -f scripts/catalog/refresh.sql` as the owner. This command also works for manual refreshes. Both paths use the same transaction-scoped advisory lock and skip unchanged revisions and project sets. Replicas skip a busy lock without waiting. The interval applies per replica. For one cluster-wide schedule enable the worker on one replica only or use an external schedule. Monitor application logs for `catalog refresh failed`. Each automatic attempt has a 30s timeout and retries at the next interval. If the operation exceeds that budget, use an external job with an appropriate timeout.

The initial creation and each refresh read all artifact names. PostgreSQL uses a concurrent refresh so ordinary readers can keep reading. Budget disk and temporary space for the refresh and index. No trigger performs a refresh on writes.

The service uses this snapshot only for principals with full read access. It checks the exact project set and revision before using totals. If the view is missing, inaccessible or stale, the service uses its live queries. Scoped users and SQLite keep the existing path. Frequent catalog changes may eliminate most cache hits. Node metadata and vulnerability counts still use their original queries.

To roll back, stop the scheduled refresh and run the command below. The application can remain online. Removing the view also removes its private index. Source tables and their data remain unchanged.

```sh
psql -X -v ON_ERROR_STOP=1 -f scripts/catalog/down.sql
```
