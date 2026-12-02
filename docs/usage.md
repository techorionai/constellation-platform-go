# Usage

Install a release:

```sh
go get github.com/techorionai/constellation-platform-go@vX.Y.Z
```

## Packages

| Package | Purpose |
| ------- | ------- |
| [`config`](#config) | Load a config struct from environment variables. |
| [`telemetry`](#telemetry) | Set up OpenTelemetry traces, metrics, and logs. |
| [`clients/postgres`](#clientspostgres) | Create a PostgreSQL pool. |
| [`clients/valkey`](#clientsvalkey) | Create a Valkey client and make keys. |
| [`migrate`](#migrate) | Run the migrations at startup with a lock. |
| [`migrate/postgres`](#migratepostgres) | PostgreSQL advisory lock and golang-migrate adapters. |
| [`health`](#health) | Liveness and readiness endpoints on the admin port. |
| [`health/postgres`](#healthpostgres) | PostgreSQL checker for readiness. |
| [`health/valkey`](#healthvalkey) | Valkey checker for readiness. |
| [`executor`](#executor) | Generic executor interfaces for commands and queries. |
| [`decorators`](#decorators) | Tracing and logging decorators for executors. |
| [`cache`](#cache) | Cache port and typed cache with `GetOrLoad`. |
| [`cache/valkey`](#cachevalkey) | Valkey adapter of the cache port. |
| [`transaction`](#transaction) | Transaction port with `AfterCommit` hooks. |
| [`transaction/postgres`](#transactionpostgres) | PostgreSQL adapter of the transaction port. |
| [`secrets`](#secrets) | Envelope encryption and storage of secrets, with master key rotation. |
| [`secrets/postgres`](#secretspostgres) | PostgreSQL adapter and migrations of the secrets store. |
| [`retention`](#retention) | Background jobs that delete expired data. |
| [`retention/postgres`](#retentionpostgres) | PostgreSQL table purger and advisory lock for retention jobs. |
| [`outbox`](#outbox) | Transactional outbox writer and relay. |
| [`outbox/postgres`](#outboxpostgres) | PostgreSQL outbox table, writer, store, and migrations. |
| [`streams`](#streams) | Event stream names, consumer groups, and the consumer runner. |
| [`streams/valkey`](#streamsvalkey) | Valkey publisher, consumer group, lag, and trim purger. |
| [`audit`](#audit) | Audit entry writer for the audit outbox. |
| [`audit/postgres`](#auditpostgres) | PostgreSQL audit outbox table, writer, and migrations. |
| [`clientinfo`](#clientinfo) | Client IP address and user agent middleware. |
| [`requestid`](#requestid) | Request ID middleware. |
| [`auth`](#auth) | Principal, token verifier port, `ByFormat`, scope checks, and HTTP middleware. |
| [`auth/jwt`](#authjwt) | JWKS token verifier for RFC 9068 access tokens. |
| [`auth/introspect`](#authintrospect) | Verifier for personal API tokens, with introspection and an in-memory cache. |
| [`auth/clientcred`](#authclientcred) | Client credentials token source and token exchange with `private_key_jwt`. |
| [`clients/identity`](#clientsidentity) | Generated identity client and manifest registry adapter. |
| [`clients/events`](#clientsevents) | Generated events client and event type registry adapter. |
| [`clients/email`](#clientsemail) | Generated email client and error map. |
| [`mcpserver`](#mcpserver) | MCP server with scoped tools, link templates, and RFC 9728 metadata. |
| [`manifest`](#manifest) | Publish the permission manifest of a service at startup. |
| [`eventtypes`](#eventtypes) | Check and register the event types of a service at startup. |
| [`webhook`](#webhook) | Standard Webhooks signing, secrets, backoff, and result classification. |
| [`egress`](#egress) | HTTP client that refuses internal addresses and follows no redirect. |
| [`celexpr`](#celexpr) | CEL filter expressions with size and cost limits. |
| [`resources/test/containers`](#resourcestestcontainers) | Start PostgreSQL and Valkey containers in tests. |
| [`resources/test/issuer`](#resourcestestissuer) | Test token issuer with a JWKS endpoint. |
| [`resources/test/mock`](#resourcestestmock) | Mocks of ports. |

Each sample in this file is a copy of an `Example` function of the package. The `example_test.go` files compile these samples.

## Startup sample

```go
ctx := context.Background()

var cfg struct {
	LogLevel slog.Level      `env:"LOG_LEVEL" envDefault:"INFO"`
	Database postgres.Config `envPrefix:"DATABASE__"`
	Valkey   valkey.Config   `envPrefix:"VALKEY__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
tel, err := telemetry.Setup(ctx, telemetry.Options{
	ServiceName: "identity", ServiceVersion: "1.0.0", LogLevel: cfg.LogLevel,
})
if err != nil {
	log.Fatal(err)
}
defer tel.Shutdown(ctx)

db, err := postgres.New(ctx, cfg.Database)
if err != nil {
	log.Fatal(err)
}
defer db.Close()

kv, err := valkey.New(ctx, cfg.Valkey)
if err != nil {
	log.Fatal(err)
}
defer kv.Close()
```

## Startup order

A service with migrations and the admin server follows this order. A failed connection in step 3 writes an `error` log record and stops the service with a non-zero exit code. The orchestrator starts it again. `clients/postgres` and `clients/valkey` have a connect timeout, so this step does not wait for a long time. The admin server already runs during `migrate.Run`, so the liveness probe gets `200` during a long migration.

A service with events runs the migrations of the outbox table first (step 5a), then its own migrations (step 5b). It starts the outbox relay, the stream consumers, and the retention jobs in step 6, after the migrations. The relay and the consumers stop when the context ends, and the consumer deletes its own consumer entry at the stop.

```go
ctx := context.Background()

var cfg struct {
	LogLevel slog.Level        `env:"LOG_LEVEL" envDefault:"INFO"`
	Database postgres.Config   `envPrefix:"DATABASE__"`
	Valkey   valkey.Config     `envPrefix:"VALKEY__"`
	Admin    health.Config     `envPrefix:"ADMIN__"`
	Auth     authjwt.Config    `envPrefix:"AUTH__"`
	Client   clientcred.Config `envPrefix:"CLIENT__"`
	Identity identity.Config   `envPrefix:"IDENTITY__"`
	Events   events.Config     `envPrefix:"EVENTS__"`
}
// 1. Load the config.
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
// 2. Set up OpenTelemetry.
tel, err := telemetry.Setup(ctx, telemetry.Options{
	ServiceName: "identity", ServiceVersion: "1.0.0", LogLevel: cfg.LogLevel,
})
if err != nil {
	log.Fatal(err)
}
// 3. Connect to PostgreSQL and Valkey, and make the checkers. A failed
// connection stops the service with a non-zero exit code.
db, err := postgres.New(ctx, cfg.Database)
if err != nil {
	log.Fatal(err)
}
kv, err := valkey.New(ctx, cfg.Valkey)
if err != nil {
	log.Fatal(err)
}
pgCheck, err := healthpg.NewChecker(ctx, db.Pool)
if err != nil {
	log.Fatal(err)
}

// Before step 4: load the manifest, and make the token source, the identity
// client with the scope identity:manifest:publish, the registry, and the
// publisher.
// A service embeds the file with //go:embed manifest.json.
perms, err := manifest.Load(fstest.MapFS{"manifest.json": {Data: []byte(
	`{"app":"demo","permissions":[],"defaultRoles":[]}`)}}, "manifest.json")
if err != nil {
	log.Fatal(err)
}
tokens, err := clientcred.New(cfg.Client)
if err != nil {
	log.Fatal(err)
}
idc, err := identity.New(cfg.Identity, tokens, []string{"identity:manifest:publish"})
if err != nil {
	log.Fatal(err)
}
publisher := manifest.NewPublisher(identity.NewManifestRegistry(idc), perms)

// Load the event type registration. A service embeds the file with
// //go:embed event-types.json and checks it in a unit test. The file gives the
// app and the types of the outbox writer. Make the events client with the
// scope events:event_type:register. The service client needs the role
// events:producer.
reg, err := eventtypes.Load(fstest.MapFS{"event-types.json": {Data: []byte(
	`{"source":"/demo","app":"demo","eventTypes":[{"type":"demo.ticket.created","description":"A ticket was created.","dataSchema":{"type":"object"}}]}`)}}, "event-types.json")
if err != nil {
	log.Fatal(err)
}
evc, err := events.New(cfg.Events, tokens, []string{"events:event_type:register"})
if err != nil {
	log.Fatal(err)
}
typesPublisher := eventtypes.NewPublisher(events.NewEventTypeRegistry(evc), reg)

// 4. Start the admin server. /livez is 200. /readyz is 503.
state := health.NewState(pgCheck, healthvk.NewChecker(kv.Raw), publisher.Checker(), typesPublisher.Checker())
admin := health.NewServer(cfg.Admin, state)
go func() {
	if err := admin.ListenAndServe(); err != nil {
		log.Print(err)
	}
}()

// 5a. Run the migrations of the outbox table before the own migrations. The
// library has its own migrations table.
outboxMigrator, err := migratepg.NewMigrator(db.Pool, outboxpg.Migrations(),
	migratepg.MigratorOptions{MigrationsTable: outboxpg.MigrationsTable})
if err != nil {
	log.Fatal(err)
}
if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, outboxpg.MigrationsTable), outboxMigrator,
	migrate.Options{Name: outboxpg.MigrationsTable}); err != nil {
	log.Fatal(err)
}

// 5b. Run the own migrations. A service embeds its files with
// //go:embed migrations/*.sql and passes fs.Sub(files, "migrations").
files := fstest.MapFS{
	"000001_init.up.sql": {Data: []byte("CREATE TABLE users (id uuid PRIMARY KEY);")},
}
migrator, err := migratepg.NewMigrator(db.Pool, files, migratepg.MigratorOptions{})
if err != nil {
	log.Fatal(err)
}
if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, ""), migrator, migrate.Options{}); err != nil {
	log.Fatal(err)
}

// 6. Start the background jobs and the API server. The verifier fetches the
// JWKS on the first request, so the service starts when identity is down.
verifier, err := authjwt.New(cfg.Auth)
if err != nil {
	log.Fatal(err)
}
verifier.Start(ctx)
// Publish the manifest in the background. The service does not wait for
// identity. /readyz is 503 until the publish succeeds.
go func() {
	if err := publisher.Run(ctx); err != nil {
		log.Print(err)
	}
}()
// Register the event types in the background. /readyz is 503 until the
// registration succeeds.
go func() {
	if err := typesPublisher.Run(ctx); err != nil {
		log.Print(err)
	}
}()
// The outbox writer gets its app and its types from the same file.
writer, err := outboxpg.NewWriter(db.Pool, outbox.Config{App: reg.App, Types: reg.Types()})
if err != nil {
	log.Fatal(err)
}
_ = writer
// Start the outbox relay, the stream consumer, and the retention jobs. The
// relay and the consumer stop when ctx ends.
relay, err := outbox.NewRelay(outboxpg.NewStore(db.Pool), streamsvk.NewPublisher(kv.Raw, "identity"), outbox.RelayOptions{})
if err != nil {
	log.Fatal(err)
}
go func() { _ = relay.Run(ctx) }()
group, err := streamsvk.NewGroup(kv.Raw, streamsvk.GroupConfig{App: "identity", Stream: "helpdesk", Group: "identity"})
if err != nil {
	log.Fatal(err)
}
consumer, err := streams.NewConsumer(group, func(ctx context.Context, m streams.Message) error {
	// The handler is idempotent by the source and the id of the event.
	return nil
}, streams.ConsumerOptions{})
if err != nil {
	log.Fatal(err)
}
go func() { _ = consumer.Run(ctx) }()
outboxPurger, err := retentionpg.NewTablePurger(db.Pool, retentionpg.TableSpec{Table: outboxpg.Table, TimeColumn: "published_at"})
if err != nil {
	log.Fatal(err)
}
locker, err := retentionpg.NewLocker(db.Pool)
if err != nil {
	log.Fatal(err)
}
retentionJobs, err := retention.NewRunner(locker, []retention.Job{
	{Name: "outbox", Config: retention.Config{Interval: time.Hour, BatchSize: 1000}, DefaultPeriod: 3 * 24 * time.Hour, Purger: outboxPurger},
	{Name: "event_stream", Config: retention.Config{Interval: time.Hour, BatchSize: 1000}, DefaultPeriod: 3 * 24 * time.Hour,
		Purger: streamsvk.NewTrimPurger(kv.Raw, "identity")},
}, retention.RunnerOptions{})
if err != nil {
	log.Fatal(err)
}
go func() { _ = retentionJobs.Run(ctx) }()
mux := http.NewServeMux()
// Protect each route: auth.RequireScopes("demo:ticket:read")(handler)
api := &http.Server{
	Addr:              ":8080",
	Handler:           requestid.Middleware()(auth.Middleware(verifier)(mux)),
	ReadHeaderTimeout: 5 * time.Second,
}
go func() {
	if err := api.ListenAndServe(); err != nil {
		log.Print(err)
	}
}()
// 7. Tell the state that the service is ready.
state.MarkStarted()

// 8. On a stop signal, do these steps in this order:
_ = admin.Drain(ctx)  // the load balancer sees 503 during DrainDelay
_ = api.Shutdown(ctx) // stop the API server
verifier.Close()      // stop the JWKS refresh and the other jobs
pgCheck.Close()
kv.Close()
db.Close()
_ = tel.Shutdown(ctx)
_ = admin.Shutdown(ctx) // the admin server stops last
```

## config

Purpose: load a config struct from environment variables. The package also gives `Secret`, a string type that does not show its value.

Import path: `github.com/techorionai/constellation-platform-go/config`

Environment variables: None. The struct of the caller gives the variables.

Use:

```go
_ = os.Setenv("IDENTITY_NAME", "identity")
_ = os.Setenv("IDENTITY_DATABASE__URL", "postgres://u:p@localhost/db")

type Database struct {
	URL config.Secret `env:"URL,required" envFile:"true"`
}
var cfg struct {
	Name     string   `env:"NAME,required"`
	Database Database `envPrefix:"DATABASE__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	fmt.Println(err)
	return
}
fmt.Println(cfg.Name, cfg.Database.URL)
// Output: identity [redacted]
```

Errors:

- `ErrInvalidPrefix`: the prefix does not match `^[A-Z][A-Z0-9]*_$`.
- Other errors name the variable and never contain the value. `Load` collects all errors into one error.

Rules and limits:

- Use the tags of `github.com/caarlos0/env/v11`: `env`, `envDefault`, and `envPrefix`. Do not use the `file` tag option.
- Only a field with `envFile:"true"` reads `<NAME>_FILE`.
- If `<NAME>` and `<NAME>_FILE` both have a value, `Load` fails.
- The config structs of the services stay in each service.

## telemetry

Purpose: set up OpenTelemetry traces, metrics, and logs, and the default `slog` logger.

Import path: `github.com/techorionai/constellation-platform-go/telemetry`

Environment variables: the standard `OTEL_*` variables. There is no prefix.

| Name | Type | Default | Use |
| ---- | ---- | ------- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | URL | None | Turns on the OTLP exporters for all signals. Optional. |
| `OTEL_EXPORTER_OTLP_<SIGNAL>_ENDPOINT` | URL | None | Turns on the OTLP exporter for one signal. `<SIGNAL>` is `TRACES`, `METRICS`, or `LOGS`. Optional. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | string | `http/protobuf` | Optional. |
| `OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER`, `OTEL_LOGS_EXPORTER` | string | None | Select an exporter, for example `console` or `none`. Optional. |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | string | `parentbased_always_on` | Optional. |
| `OTEL_RESOURCE_ATTRIBUTES` | string | None | Extra resource attributes. Optional. |
| `OTEL_SERVICE_NAME` | string | None | `Options.ServiceName` wins over it. Optional. |

Use:

```go
ctx := context.Background()
p, err := telemetry.Setup(ctx, telemetry.Options{
	ServiceName:    "identity",
	ServiceVersion: "1.0.0",
	LogLevel:       slog.LevelInfo,
})
if err != nil {
	fmt.Println(err)
	return
}
defer func() { _ = p.Shutdown(ctx) }()
fmt.Println("ready")
// Output: ready
```

Errors:

- `ErrMissingServiceName`: `Options.ServiceName` is empty.

Rules and limits:

- A signal gets an exporter only if `OTEL_<SIGNAL>_EXPORTER`, `OTEL_EXPORTER_OTLP_ENDPOINT`, or `OTEL_EXPORTER_OTLP_<SIGNAL>_ENDPOINT` has a value. Without these variables, the service makes no outbound connection.
- Call `Shutdown` before the process stops. A second call returns nil.
- `Shutdown` also resets the global state that `Setup` set, if this `Provider` is the one of the last `Setup` call. The global tracer, meter, and logger providers become no-op providers, the global propagator becomes empty, and the default `slog` logger returns to the logger from before `Setup`.
- `Setup` sets global state. Call it one time for each process.
- The log level comes from `Options.LogLevel`. `OTEL_LOG_LEVEL` does not change it.

## clients/postgres

Purpose: create a `pgxpool` connection pool with tracing, pool metrics, and a required database name.

Import path: `github.com/techorionai/constellation-platform-go/clients/postgres`

Environment variables: nest `postgres.Config` with `envPrefix:"DATABASE__"`.

| Name | Type | Default | Use |
| ---- | ---- | ------- | --- |
| `<PREFIX>DATABASE__URL` | secret | None | Required. Also `<PREFIX>DATABASE__URL_FILE`. |
| `<PREFIX>DATABASE__NAME` | string | None | Required. Matches `^[a-z_][a-z0-9_]{0,62}$`. |
| `<PREFIX>DATABASE__MAX_CONNS` | int | `10` | Optional. |
| `<PREFIX>DATABASE__MIN_CONNS` | int | `0` | Optional. |
| `<PREFIX>DATABASE__CONNECT_TIMEOUT` | duration | `5s` | Optional. |

Use:

```go
ctx := context.Background()

var cfg struct {
	Database postgres.Config `envPrefix:"DATABASE__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
client, err := postgres.New(ctx, cfg.Database)
if err != nil {
	log.Fatal(err)
}
defer client.Close()

var name string
if err := client.Pool.QueryRow(ctx, "SELECT current_database()").Scan(&name); err != nil {
	log.Fatal(err)
}
fmt.Println(name)
```

Errors:

- `ErrInvalidURL`: the URL does not start with `postgres://` or `postgresql://`, or the URL has a query key that changes the target of the connection (see the rules below).
- `ErrInvalidDatabaseName`: the name is empty or does not match the pattern.
- `ErrSystemDatabase`: the name is `postgres`, `template0`, or `template1`.
- `ErrDatabaseMismatch`: the database in the URL, or `current_database()`, is not `Database`.

No error contains the URL or the password.

Rules and limits:

- Accepted URL forms: `postgres://` and `postgresql://` URLs only. A keyword/value string, for example `host=a dbname=b`, is not accepted.
- The URL must not have the query keys `dbname`, `database`, `host`, `hostaddr`, `port`, `service`, or `servicefile` (the check ignores letter case). `pgx` lets these keys override the parts of the URL, so `ConnString` and `New` return `ErrInvalidURL` for them. The error names the key and never contains the value.
- Production TLS rule: use `sslmode=verify-full` in the URL. `New` writes a `warn` log record if the URL has no `sslmode`, or has `disable`, `allow`, or `prefer`. With these values, an attacker on the network can force plain text and read the password. The package does not require TLS, because the URL sets the TLS mode.
- Each service has its own database user, and the user has access to its own database only. Sample SQL:

  ```sql
  CREATE ROLE identity LOGIN PASSWORD '<password>';
  CREATE DATABASE identity OWNER identity;
  REVOKE CONNECT ON DATABASE identity FROM PUBLIC;
  GRANT CONNECT ON DATABASE identity TO identity;
  ```

- Do not set `PG*` variables (for example `PGHOST` or `PGDATABASE`) for a service. `pgxpool` uses them as defaults for the parts that the URL does not give. `PGDATABASE` has no effect on the database, but other variables can fill other parts of the connection.
- Another package that needs a connection string uses `Config.ConnString()`. It does not use `URL` directly.
- `Conn(ctx, pool)` returns the transaction in `ctx`, or the pool if `ctx` has no transaction. Both have the type `Querier` (`Exec`, `Query`, `QueryRow`, and `SendBatch`). Each repository adapter gets its connection with `postgres.Conn(ctx, r.pool)` for each call, so that it joins the transaction of the caller. A repository that uses the pool directly does not join the transaction.
- `ContextWithTx` and `TxFromContext` carry the transaction in the context. Only the transaction adapter ([`transaction/postgres`](#transactionpostgres)) calls `ContextWithTx`.
- `Client.Pool` is the `*pgxpool.Pool`. `Client.Close()` stops the pool metrics, then closes the pool.
- Metrics: see the table in [conventions.md](conventions.md#metrics). The metrics use the global meter provider.

## clients/valkey

Purpose: create a `valkey-go` client with tracing, connection metrics, and a required key prefix. The `Keyspace` type makes the keys.

Import path: `github.com/techorionai/constellation-platform-go/clients/valkey`

Environment variables: nest `valkey.Config` with `envPrefix:"VALKEY__"`.

| Name | Type | Default | Use |
| ---- | ---- | ------- | --- |
| `<PREFIX>VALKEY__ADDRESS` | string | None | Required. |
| `<PREFIX>VALKEY__USERNAME` | string | Empty | Optional. An empty value means the `default` user. `New` writes a `warn` log record. |
| `<PREFIX>VALKEY__PASSWORD` | secret | Empty | Optional. Also `<PREFIX>VALKEY__PASSWORD_FILE`. |
| `<PREFIX>VALKEY__TLS` | bool | `false` | Optional. |
| `<PREFIX>VALKEY__DIAL_TIMEOUT` | duration | `5s` | Optional. |
| `<PREFIX>VALKEY__KEY_PREFIX` | string | None | Required. Matches `^[a-z][a-z0-9_]{0,31}$`. |

Use:

```go
ctx := context.Background()

var cfg struct {
	Valkey valkey.Config `envPrefix:"VALKEY__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
client, err := valkey.New(ctx, cfg.Valkey)
if err != nil {
	log.Fatal(err)
}
defer client.Close()

// Make each key with the Keyspace, so that it has the key prefix.
key := client.Keys.Key("session", "42")
cmd := client.Raw.B().Set().Key(key).Value("1").Build()
if err := client.Raw.Do(ctx, cmd).Error(); err != nil {
	log.Fatal(err)
}
```

Keyspace sample:

```go
ks, err := valkey.NewKeyspace("identity")
if err != nil {
	fmt.Println(err)
	return
}
fmt.Println(ks.Key("session", "42"))
fmt.Println(ks.Pattern("session"))
// Output:
// identity:session:42
// identity:session:*
```

Errors:

- `ErrInvalidKeyPrefix`: the key prefix does not match the pattern.
- `New` returns an error that wraps the error of the context, if the context is canceled. A failed `New` leaves no open connection.

Rules and limits:

- Each service needs its own ACL user. Sample command:

  ```txt
  ACL SETUSER identity on >password ~identity:* +@all -@admin -@dangerous -function -script|flush -script|kill
  ```

  - `-@dangerous` refuses `FLUSHALL`, `FLUSHDB`, `KEYS`, and other commands of that category.
  - `-function`, `-script|flush`, and `-script|kill` refuse the commands that change or read the function libraries and the script cache. These are global for the server, and a key pattern does not apply to them.
  - `EVAL`, `EVALSHA`, and `FCALL` stay allowed, because Valkey checks their key arguments against the key pattern.
- Production TLS rule: set `<PREFIX>VALKEY__TLS` to `true` when the client has a password. `New` writes a `warn` log record if there is a password and `TLS` is `false`, because the server then reads the password in plain text. The package does not require TLS.
- The client turns off the client-side cache of `valkey-go` (`DisableCache: true`). The cache is on by default and uses server-assisted invalidation with `CLIENT TRACKING`. This package does not use client-side caching.
- If the server does not allow custom ACL users (some managed services), use one Valkey instance for each service.
- The operator loads Valkey functions with an admin user. A service does not load its own functions.
- `valkey-go` commands are typed builders, so the package cannot add the prefix. Make each key with `Client.Keys`. The ACL rule makes Valkey refuse a key without the prefix.
- A key name never contains a secret value. Test I15 shows that `SCAN 0 MATCH *` with an ACL user that has the key pattern `~identity:*` returns the key names of other services (the test result is `true`). `RANDOMKEY` can also return them. Use a hash of the secret in the key name.
- A key part from outside input must not contain `:`. `Key("a:b")` is equal to `Key("a", "b")`. The caller checks it. `Key` panics for an empty part.
- `Pattern` escapes the glob characters `*`, `?`, `[`, `]`, and `\` in each part.
- Connection metrics come from `valkeyotel` and use the global meter provider:

  | Metric | Type | Meaning |
  | ------ | ---- | ------- |
  | `valkey_dial_attempt` | Counter | Dial attempts. |
  | `valkey_dial_success` | Counter | Successful dials. |
  | `valkey_dial_conns` | UpDownCounter | Open connections. |
  | `valkey_dial_latency` | Histogram, `s` | Dial latency. |
  | `valkey_command_duration_seconds` | Histogram, `s` | Command duration. |
  | `valkey_command_errors` | Counter | Command errors. |

  `valkey-go` does not use a classic pool, so "used" and "idle" counts do not apply. `valkeyotel` also makes a span for each command.

## migrate

Purpose: run the database migrations of a service at startup. Only one instance runs the migrations. The other instances wait. The package is a port with the function `Run`. The adapters are in [`migrate/postgres`](#migratepostgres).

Import path: `github.com/techorionai/constellation-platform-go/migrate`

Environment variables: None.

Use:

```go
res, err := migrate.Run(context.Background(), sampleLocker{}, sampleMigrator{}, migrate.Options{})
if err != nil {
	fmt.Println(err)
	return
}
fmt.Println(res.Applied, res.ToVersion)
// Output: 2 3
```

`sampleLocker` and `sampleMigrator` do no database work. A service uses the adapters of `migrate/postgres`.

Errors:

- `ErrLockTimeout`: `Run` did not get the lock in `Options.LockTimeout`.
- `ErrDirty`: the database has a failed migration.
- `ErrInvalidOptions`: `Options.Name` does not match `^[a-z_][a-z0-9_]{0,62}$`, or `Options.LockTimeout` is negative. `Run` does not call `Lock`.
- If the context ends, the error wraps the error of the context.

Rules and limits:

- `Run` takes the lock, calls `Up`, and releases the lock. The release also happens when `Up` fails or when the context ends.
- `Options.LockTimeout` is the maximum wait for the lock. `0` gives 10 minutes. A waiting instance can wait longer than 15 seconds, which is the golang-migrate default.
- `Options.Name` names the migration set. An empty name gives `schema_migrations`. Use the same name for the locker, for `MigratorOptions.MigrationsTable`, and for `Options.Name`.
- The package must not import a database driver or `net/http`. The `depguard` rules enforce it.
- `Run` writes log records, makes the span `migrate.run`, and records the metric `migrate.duration` (histogram, unit `s`). All three have the attribute `migrate.name`. The metric also has the attribute `outcome`:

  | `outcome` | When |
  | --------- | ---- |
  | `ok` | `Up` returned no error and `Ahead` is false. |
  | `ahead` | `Up` returned no error and `Ahead` is true. |
  | `lock_timeout` | `Run` returned `ErrLockTimeout`. |
  | `dirty` | `Run` returned `ErrDirty`. |
  | `canceled` | The error wraps `context.Canceled` or `context.DeadlineExceeded`. |
  | `error` | All other errors. |

- On an error, the span has the status `Error` with the outcome as description, and the attribute `error.type` with the Go type of the innermost error. The span has no error event and no error text.
- The error log record of `Run` holds the full error text. The error of a failed migration can contain SQL text and database detail, for example the values of a row in a unique violation. Do not write secrets or personal data in migration files. Give read access to the logs only to people who can read the database.
- If `Result.Ahead` is true, the database version is higher than the newest version in the source. `Run` writes a `warn` log record with `from_version` and `to_version`, which are the database version. This is normal during a rolling upgrade or a rollback.

## migrate/postgres

Purpose: the PostgreSQL adapters of `migrate`. `Locker` is a session advisory lock. `Migrator` runs golang-migrate on one pool connection.

Import path: `github.com/techorionai/constellation-platform-go/migrate/postgres`

Environment variables: None.

Use:

```go
ctx := context.Background()

var cfg struct {
	Database clientpg.Config `envPrefix:"DATABASE__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
db, err := clientpg.New(ctx, cfg.Database)
if err != nil {
	log.Fatal(err)
}
defer db.Close()

files := fstest.MapFS{
	"000001_create_users.up.sql":   {Data: []byte("CREATE TABLE users (id uuid PRIMARY KEY);")},
	"000001_create_users.down.sql": {Data: []byte("DROP TABLE users;")},
}
migrator, err := migratepg.NewMigrator(db.Pool, files, migratepg.MigratorOptions{})
if err != nil {
	log.Fatal(err)
}
locker := migratepg.NewLocker(db.Pool, "")
if _, err := migrate.Run(ctx, locker, migrator, migrate.Options{}); err != nil {
	log.Fatal(err)
}
```

Errors:

- `ErrPoolTooSmall`: the pool has `MaxConns` below 2.
- `NewMigrator` also returns an error if the source has no migration file, or if `MigrationsTable` does not match `^[a-z_][a-z0-9_]{0,62}$`.
- `Up` returns an error that wraps `migrate.ErrDirty` if the database is dirty. No error contains a connection string or a password, because the migrator uses the pool and gets no URL. An error of a failed migration can contain the SQL text and the database detail, for example row values. `Run` writes this text to the log. See [migrate](#migrate).

Rules and limits:

- The lock key is `int64` of the 64-bit FNV-1a hash of `constellation:migrate:` plus the name. golang-migrate takes its own advisory lock after this lock. The keys are different, so there is no deadlock.
- `Lock` takes one connection from the pool and runs `pg_advisory_lock`. If `Lock` fails, also when the context ends, the adapter closes the connection and does not return it to the pool.
- `NewMigrator` does no database work and gets no connection.
- `Run` uses two pool connections at the same time: one for the lock and one for golang-migrate. The pool needs `MaxConns` of 2 or more. `Up` closes its connection at the end, also after an error. The pool stays open.
- The migration files are at the root of the source. A service that embeds `migrations/*.sql` passes `fs.Sub(files, "migrations")`.
- The migrator runs up migrations only. An operator runs a down migration by hand.
- If the database version is higher than the newest version in the source, `Up` applies nothing and returns `Result{Ahead: true}`.
- If the context ends during a migration, `Up` completes the current migration, applies no more, and returns the error of the context. The database is not dirty. The grace period of the orchestrator must be longer than the longest single migration.
- A dirty database stops the service. See "Dirty database" below.
- A connection pooler such as PgBouncer in transaction mode breaks session advisory locks. Migrations need a direct connection or a pool in session mode.
- `Up` uses `database/sql` and `stdlib.OpenDBFromPool`. The golang-migrate driver `database/pgx/v5` of the version in `go.mod` has no `WithConnection` function, so the migrator uses `WithInstance`. The `MaxConns` check is the control for the wait for a connection.
- golang-migrate sends each file in one call. PostgreSQL runs a call with more than one statement in one implicit transaction. A file with `CREATE INDEX CONCURRENTLY` must have only that statement.

Dirty database. A failed migration leaves the database dirty, and the next start returns `ErrDirty` with the version. The operator does these steps:

1. Read the version in the table `schema_migrations` (or the table of the migration set).
2. Fix the database by hand, so that it matches a complete migration or the version before it.
3. Run `migrate force <version>` of the golang-migrate CLI with a direct connection.
4. Start the service again.

## health

Purpose: the liveness and readiness endpoints on a separate admin port. The package is a port with the interface `Checker`, the readiness `State`, the handlers, and the admin `Server`.

Import path: `github.com/techorionai/constellation-platform-go/health`

Environment variables: nest `health.Config` with `envPrefix:"ADMIN__"`.

| Name | Type | Default | Use |
| ---- | ---- | ------- | --- |
| `<PREFIX>ADMIN__ADDR` | string | `:9090` | Optional. |
| `<PREFIX>ADMIN__CHECK_TIMEOUT` | duration | `2s` | Optional. |
| `<PREFIX>ADMIN__DRAIN_DELAY` | duration | `5s` | Optional. |

Use. The checkers are optional. A service gives only the checkers that it needs:

```go
ctx := context.Background()
var (
	db *clientpg.Client
	kv *clientvk.Client
)
pgCheck, err := healthpg.NewChecker(ctx, db.Pool)
if err != nil {
	log.Fatal(err)
}
defer pgCheck.Close()

states := []*health.State{
	// PostgreSQL only
	health.NewState(pgCheck),
	// Valkey only
	health.NewState(healthvk.NewChecker(kv.Raw)),
	// Both
	health.NewState(pgCheck, healthvk.NewChecker(kv.Raw)),
	// None, for a service that has no database
	health.NewState(),
}
for _, state := range states {
	state.MarkStarted()
}
```

A custom checker:

```go
state := health.NewState(alwaysOK{})
handler := health.NewHandler(state, health.Config{})

get := func(path string) string {
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
	body, _ := io.ReadAll(rec.Result().Body)
	return fmt.Sprintf("%d %s", rec.Code, body)
}
fmt.Print(get("/readyz"))
state.MarkStarted()
fmt.Print(get("/readyz"))
// Output:
// 503 {"type":"about:blank","title":"Service Unavailable","status":503,"detail":"The service is not ready.","code":"service_not_ready"}
// 200 {"status":"ready","checks":{"cache":"ok"}}
```

`alwaysOK` is a type with the methods `Name() string` and `Check(ctx) error`. Each such type is a checker.

The admin server and the graceful stop:

```go
ctx := context.Background()
state := health.NewState()
srv := health.NewServer(health.Config{Addr: ":9090"}, state)
go func() {
	if err := srv.ListenAndServe(); err != nil {
		log.Print(err)
	}
}()

// ... run the migrations and start the API server ...
state.MarkStarted()

// On a stop signal:
_ = srv.Drain(ctx)    // /readyz is 503 during DrainDelay
_ = srv.Shutdown(ctx) // the admin server stops last
```

Errors: `NewState` panics if a checker has an empty name or if two checkers have the same name. This is a programming error. `Server.Drain` returns the error of the context if the context ends before `DrainDelay`.

Rules and limits:

- `/livez` is `200` with `{"status":"ok"}` while the process runs.
- `/readyz` is `503` until `State.MarkStarted()`, and `503` again after `State.MarkDraining()`. After the start, it runs all checkers at the same time. Each checker gets a context with `CheckTimeout`. If all pass, the response is `200` with `{"status":"ready","checks":{...}}`. The body has only the checks in the list. A checker that has no result after `CheckTimeout` is a failed check, also if it does not obey its context.
- A `503` body is a problem document (`application/problem+json`, RFC 9457) with the same field names as the `Problem` model of `constellation-contracts`: `type`, `title`, `status`, `detail`, and `code` (`service_not_ready`). The body never contains the error text of a checker. The handler writes that text to the log at the `warn` level.
- The admin handlers make no OpenTelemetry spans, so a `503` body has no `traceId`.
- The admin server has no authentication. Do not publish the admin port at the edge. Use it for the probes of the orchestrator only.
- `DrainDelay` must be longer than the time that the load balancer needs to remove the instance. For a readiness probe, this time is the probe period multiplied by the failure threshold. It must also be longer than the time that the platform needs to remove a stopping instance from the load balancer.
  - Kubernetes: a readiness probe with `periodSeconds: 5` and `failureThreshold: 2` needs 10 seconds. Set `DrainDelay` to 15 seconds, and set `terminationGracePeriodSeconds` to more than `DrainDelay` plus the stop time of the service.
  - DigitalOcean App Platform: the health check settings of the component give the period and the failure threshold. Use the same calculation.
  - The default of 5 seconds suits a probe period of 2 seconds with a failure threshold of 2.
- The server timeouts are: read header 5 seconds, read 10 seconds, write 10 seconds or `CheckTimeout` plus 5 seconds (the longer one), idle 60 seconds.
- `health` can import `net/http`. It cannot import `pgx` or `valkey-go`.

## health/postgres

Purpose: the PostgreSQL checker of `health`.

Import path: `github.com/techorionai/constellation-platform-go/health/postgres`

Environment variables: None.

Use:

```go
ctx := context.Background()

var cfg struct {
	Database clientpg.Config `envPrefix:"DATABASE__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
db, err := clientpg.New(ctx, cfg.Database)
if err != nil {
	log.Fatal(err)
}
defer db.Close()

check, err := healthpg.NewChecker(ctx, db.Pool)
if err != nil {
	log.Fatal(err)
}
defer check.Close()

state := health.NewState(check)
state.MarkStarted()
```

Errors: `NewChecker` returns an error if the pool is nil or if it cannot make the dedicated pool.

Rules and limits:

- `NewChecker` copies the config of the service pool. It sets `MaxConns` to 1, `MinConns` to 0, and the tracer to nil. It makes a dedicated pool. The check uses the same database and user as the service. A full service pool does not make the check fail, and a real PostgreSQL failure does.
- The checker uses one more connection for each instance. Include it in `max_connections` of the server.
- `Name()` is `postgres`. `Check` calls `Ping`. `Close()` closes the dedicated pool and not the service pool.

## health/valkey

Purpose: the Valkey checker of `health`.

Import path: `github.com/techorionai/constellation-platform-go/health/valkey`

Environment variables: None.

Use:

```go
ctx := context.Background()

var cfg struct {
	Valkey clientvk.Config `envPrefix:"VALKEY__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
kv, err := clientvk.New(ctx, cfg.Valkey)
if err != nil {
	log.Fatal(err)
}
defer kv.Close()

state := health.NewState(healthvk.NewChecker(kv.Raw))
state.MarkStarted()
```

Errors: None. `Check` returns the error of the `PING`.

Rules and limits: `Name()` is `valkey`. `Check` sends `PING`. `valkey-go` sends commands over shared connections, so a busy client does not block the `PING`. `valkeyotel` makes a span for each `PING`. The trace sampler can drop these spans.

## executor

Purpose: give the generic executor interfaces of the hexagonal architecture guide. A command or a query implements them. A decorator implements the same interface.

Import path: `github.com/techorionai/constellation-platform-go/executor`

Environment variables: None.

Use:

```go
var create executor.Executor[CreateOrder] = executor.Func[CreateOrder](
	func(_ context.Context, p CreateOrder) error {
		fmt.Println("create", p.ID)
		return nil
	},
)
err := create.Execute(context.Background(), CreateOrder{ID: "o1"})
fmt.Println(err)
// Output:
// create o1
// <nil>
```

Errors: None. The package returns the error of the function.

Rules and limits:

- `Executor[P]` has `Execute(ctx, params) error`. `ExecutorWithReturn[P, R]` has `Execute(ctx, params) (R, error)`.
- `Func` and `FuncWithReturn` turn a function into an executor. Tests and small use cases use them.

## decorators

Purpose: add tracing and logging to an executor.

Import path: `github.com/techorionai/constellation-platform-go/decorators`

Environment variables: None.

Use:

```go
var cmd executor.ExecutorWithReturn[CreateOrder, string] = executor.FuncWithReturn[CreateOrder, string](
	func(_ context.Context, p CreateOrder) (string, error) { return "created " + p.ID, nil },
)
// The recommended order, innermost first: the command, logging, tracing.
cmd = decorators.ApplyLogging(cmd, "CreateOrder")
cmd = decorators.ApplyTracing(cmd, "CreateOrder")

res, err := cmd.Execute(context.Background(), CreateOrder{ID: "o1"})
fmt.Println(res, err)
// Output: created o1 <nil>
```

Use `WithErrorClassifier` for expected errors:

```go
errValidation := errors.New("validation")
cmd := executor.FuncWithReturn[int, int](func(context.Context, int) (int, error) { return 0, errValidation })
// A validation error is expected. The span keeps the status Unset.
traced := decorators.ApplyTracing[int, int](cmd, "Validate",
	decorators.WithErrorClassifier(func(err error) bool { return !errors.Is(err, errValidation) }))
_, err := traced.Execute(context.Background(), 1)
fmt.Println(err)
// Output: validation
```

Errors: a decorator returns the error of the wrapped executor without a change, so `errors.Is` and `errors.As` work. An invalid name causes a panic when you make the decorator.

Rules and limits:

- Functions: `ApplyTracing`, `ApplyLogging`, `ApplyTracingNoResult`, and `ApplyLoggingNoResult`. The `NoResult` forms wrap `executor.Executor`.
- The name matches `^[A-Za-z][A-Za-z0-9_.]{0,63}$`.
- `ApplyTracing` makes the span `executor:<name>` with the attribute `executor.name`, and records `executor.duration`. See the metrics table in [conventions.md](conventions.md#metrics).
- `WithErrorClassifier(func(error) bool)`: return false for an expected error, for example a validation error or "not found". The span records the error event and keeps the status `Unset`, and `outcome` is `expected_error`. Without this option, each error is a failure.
- `ApplyLogging` writes a `debug` record `executor completed` on success and a record `executor failed` on an error. The level of the second record is `error`. `WithErrorLevel(func(error) slog.Level)` changes it, for example to `info` for a validation error.
- A decorator never logs the params or the result, because they can contain secrets and personal data.
- Options: `WithTracerProvider`, `WithMeterProvider`, `WithLogger`, `WithErrorLevel`, and `WithErrorClassifier`. The defaults are the global providers and `slog.Default()`.
- The decorator reads the global providers and `slog.Default()` when it is made, and it keeps them. Make the decorators after `telemetry.Setup`. A decorator that is made before `telemetry.Setup` keeps the old logger and the old providers.
- Order, innermost first: the command, then logging, then tracing. Tracing is the outermost decorator, so the log records have the `trace_id` of the executor span.

## cache

Purpose: the cache port and the typed cache. The adapter is in [`cache/valkey`](#cachevalkey).

Import path: `github.com/techorionai/constellation-platform-go/cache`

Environment variables: None.

Use:

```go
// A service uses the Valkey adapter. This sample uses the mock store.
var store cache.Store = &mock.CacheStore{}
profiles := cache.New[Profile](store, "profile")

load := func(context.Context) (Profile, error) {
	fmt.Println("load")
	return Profile{Name: "Ada"}, nil
}
for range 2 {
	p, err := profiles.GetOrLoad(context.Background(), "user:42", time.Minute, load)
	fmt.Println(p.Name, err)
}
// Output:
// load
// Ada <nil>
// Ada <nil>
```

`Instrument` records the store metrics for code that uses a `Store` without `Cache[T]`:

```go
store := cache.Instrument(&mock.CacheStore{}, "raw")
err := store.Set(context.Background(), "k", []byte("v"), time.Minute)
fmt.Println(err)
// Output: <nil>
```

Errors:

- `ErrMiss`: the key does not exist.
- `ErrInvalidKey`: the key is empty or longer than 256 bytes.
- `ErrInvalidTTL`: the TTL is shorter than 1 millisecond or longer than 30 days.
- `ErrTooLarge`: the value is longer than 1 MiB.
- `ErrDecode`: a stored value does not decode.
- `ErrLoadPanic`: the `load` function of `GetOrLoad` panicked. `GetOrLoad` recovers the panic, writes an `error` log record with the type of the panic value, and returns this error to all callers that wait for the same load. The error text does not contain the panic value.

Rules and limits:

- `Store` has `Get`, `Set`, and `Delete`. `cache.CheckKey`, `cache.CheckTTL`, and `cache.CheckValue` do the checks. Each adapter calls them before it sends a command.
- The namespace of `New` matches `^[a-z][a-z0-9_]{0,31}$`. An invalid namespace causes a panic. The store key is `<namespace>:<key>`, so the namespace counts in the limit of 256 bytes.
- A cache entry always has a TTL. Use a short TTL for data that changes.
- The default codec is JSON. `WithCodec` changes it. The JSON codec writes a `config.Secret` field as `"[redacted]"` without an error. Do not put secrets in the cache.
- `GetOrLoad` checks the key and the TTL first. It returns `ErrInvalidKey` or `ErrInvalidTTL` without a call of `load`.
- A miss, a decode error, and a store error all lead to a call of `load`. A store error or a decode error gives a `warn` log record. The cache is not the source of truth.
- Calls for the same key in one process at the same time share one `load` call and one `Set`. Other instances can also load. `load` gets the context of the first caller without its cancel, with a time limit. `WithLoadTimeout(d)` sets it. The default is 10 seconds. If the context of a caller ends, that caller returns the context error and `load` continues for the other callers.
- If `load` returns an error, `GetOrLoad` returns it and stores nothing.
- Each method makes a span `cache.<method>` with the attributes `cache.namespace` and `cache.hit`. A span, a log record, or a metric attribute never contains a key or a value.
- Metrics: see [conventions.md](conventions.md#metrics).
- In `WithinTx`, call `Set` and `Delete` through `AfterCommit`. Do not call `GetOrLoad` in a `WithinTx` that changes the data that `load` reads.

## cache/valkey

Purpose: the Valkey adapter of `cache.Store`.

Import path: `github.com/techorionai/constellation-platform-go/cache/valkey`

Environment variables: None. The adapter uses the client of [`clients/valkey`](#clientsvalkey).

Use:

```go
ctx := context.Background()

var cfg struct {
	Valkey clientvk.Config `envPrefix:"VALKEY__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
kv, err := clientvk.New(ctx, cfg.Valkey)
if err != nil {
	log.Fatal(err)
}
defer kv.Close()

profiles := cache.New[Profile](cachevk.NewStore(kv), "profile")
p, err := profiles.GetOrLoad(ctx, "user:42", time.Minute,
	func(context.Context) (Profile, error) { return Profile{Name: "Ada"}, nil })
if err != nil {
	log.Fatal(err)
}
log.Print(p.Name)
```

Errors: the errors of `cache`. `Get` maps a nil reply to `cache.ErrMiss`. It wraps each other error, for example `NOPERM`, and that error is not `ErrMiss`.

Rules and limits:

- The adapter makes each key with `client.Keys.Key("cache", key)`. Example: the cache key `user:42` in namespace `profile` is `identity:cache:profile:user:42` for the key prefix `identity`. The ACL rule `~identity:*` covers it.
- Commands: `GET`, `SET key value PX <ms>`, and `DEL`. `Set` rounds the TTL up to whole milliseconds.
- `Delete` sends one `DEL` for each key in one `DoMulti` call. It works in standalone mode and in cluster mode, where the keys can be in different slots. `Delete` with no keys sends no command. If one or more `DEL` commands fail, it returns the errors joined.
- The tests use a standalone Valkey. They do not use a Valkey cluster.

## transaction

Purpose: the transaction port. The adapter is in [`transaction/postgres`](#transactionpostgres).

Import path: `github.com/techorionai/constellation-platform-go/transaction`

Environment variables: None.

Use:

```go
// A service uses the adapter of transaction/postgres. This sample uses the
// mock, which follows the same rules for the hooks.
var tx transaction.Transactor = &mock.Transactor{}
ctx := context.Background()

err := tx.WithinTx(ctx, func(ctx context.Context) error {
	tx.AfterCommit(ctx, func(context.Context) { fmt.Println("after commit") })
	fmt.Println("in transaction")
	return nil
}, transaction.Name("create_order"))
fmt.Println(err)
// Output:
// in transaction
// after commit
// <nil>
```

Errors:

- `ErrSerialization`: the database stopped the transaction because of a conflict. The caller can try again. The package does not retry.
- `ErrNestedOptions`: a nested `WithinTx` call has `ReadOnly` or `Isolation`.
- `ErrInvalidOption`: the name does not match `^[a-z][a-z0-9_]{0,63}$`, or the isolation level is not defined. `WithinTx` returns it before it starts the transaction and before it calls `fn`.
- `ErrForeignTx`: the context has a transaction that the transaction adapter did not start.

Rules and limits:

- Options: `ReadOnly()`, `Isolation(level)`, and `Name(name)`. The levels are `ReadCommitted` (default), `RepeatableRead`, and `Serializable`. `Name` gives the transaction a name for the span and the metrics. The default is `unnamed`. The names are fixed in the code.
- `Resolve(opts...)` checks the options and returns the settings. The adapter and `mock.Transactor` call it. `Settings.HasTxOptions()` tells if the options include `ReadOnly` or `Isolation`.
- `WithinTx` commits if `fn` returns nil. It rolls back if `fn` returns an error or panics.
- If the commit returns an error, the outcome is unknown. The server can have committed the transaction when the connection broke or the time limit ended. `WithinTx` returns an error and does not run the `AfterCommit` hooks, so a cache entry that a hook would delete stays until its TTL ends. Do not assume that the work did not happen. Make the work idempotent, or read the data again before a retry.
- A nested `WithinTx` joins the outer transaction. It can set `Name` only. There are no savepoints, so an inner error that the outer function ignores does not roll back the inner work alone.
- `AfterCommit` rules:
  - The hooks run in the order of registration after the commit of the outermost transaction. They do not run if the transaction rolls back or the commit fails.
  - A hook gets a context without the cancel of the caller, with a time limit. A hook must obey its context.
  - A hook does not return an error. A panic in a hook is recovered and logged, and the next hooks still run.
  - Outside a transaction, `AfterCommit` runs the hook at once.
- The package must not import a database driver or `net/http`. The `depguard` rules enforce it.

## transaction/postgres

Purpose: the PostgreSQL adapter of `transaction.Transactor`.

Import path: `github.com/techorionai/constellation-platform-go/transaction/postgres`

Environment variables: None. The adapter uses the pool of [`clients/postgres`](#clientspostgres).

Use:

```go
ctx := context.Background()

var cfg struct {
	Database clientpg.Config `envPrefix:"DATABASE__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
db, err := clientpg.New(ctx, cfg.Database)
if err != nil {
	log.Fatal(err)
}
defer db.Close()

tx := txpg.NewTransactor(db.Pool)
err = tx.WithinTx(ctx, func(ctx context.Context) error {
	// A repository gets its connection with Conn for each call. It joins
	// this transaction.
	_, err := clientpg.Conn(ctx, db.Pool).Exec(ctx, "INSERT INTO items (id) VALUES ($1)", "i1")
	if err != nil {
		return err
	}
	tx.AfterCommit(ctx, func(context.Context) { log.Print("committed") })
	return nil
}, transaction.Name("create_item"))
if err != nil {
	log.Fatal(err)
}
```

Errors: the errors of `transaction`. SQLSTATE `40001` and `40P01` give an error that wraps `transaction.ErrSerialization` and the original error. If `fn` returns an error and the rollback also fails, `WithinTx` returns both errors joined.

Rules and limits:

- `NewTransactor(pool, opts...)`. `WithHookTimeout(d)` sets the time limit of each `AfterCommit` hook. The default is 5 seconds. A value of 0 or less causes a panic.
- `WithinTx` starts a transaction with the options, calls `fn` with a context that has the transaction, and commits or rolls back. A panic in `fn` rolls back, then the same panic goes on. If `fn` calls `runtime.Goexit` (for example through `testing.T.FailNow`), `WithinTx` rolls back, releases the connection, and records the outcome `goexit`.
- The commit and the rollback use a context that keeps the values of the caller context but not its cancel. The commit has a time limit of 30 seconds and the rollback has a time limit of 10 seconds. A cancel of the caller context after `fn` returns nil does not stop the commit.
- If a hook does not end in the time limit, the adapter writes an `error` log record and goes on with the next hook. The goroutine of that hook ends later. `WithinTx` returns after all hooks end or reach the time limit.
- The hook list is safe for concurrent use. Goroutines that `fn` starts can call `AfterCommit`.
- The hook list closes when the outermost transaction ends. A call of `AfterCommit` after that drops the hook and writes an `error` log record.
- Only the transaction adapter calls `clients/postgres.ContextWithTx`. If the context has a transaction but no hook list of the adapter, `AfterCommit` panics and `WithinTx` returns `ErrForeignTx`.
- The adapter makes the span `db.transaction` with the attributes `db.transaction.name`, `db.transaction.isolation`, and `db.transaction.read_only`. The span has the `outcome` and no error text.
- Metrics: see [conventions.md](conventions.md#metrics).

## secrets

Purpose: store secret values (LLM API keys, SMTP credentials, webhook signing keys, OAuth client secrets) with envelope encryption. `Seal` and `Open` do the encryption. `Service` checks the names and the sizes and stores the envelopes through the `Repository` port. `KeyRing` holds the master keys.

Import path: `github.com/techorionai/constellation-platform-go/secrets`

Environment variables (with the prefix of the service and `SECRETS__`, for example `IDENTITY_SECRETS__MASTER_KEY`):

| Variable | Required | Meaning |
| -------- | -------- | ------- |
| `MASTER_KEY` or `MASTER_KEY_FILE` | Yes | The current master key: 32 bytes, base64 (standard encoding). |
| `MASTER_KEY_ID` | Yes | The ID of the current key. It matches `^[a-z0-9-]{1,32}$`. |
| `PREVIOUS_KEYS` or `PREVIOUS_KEYS_FILE` | No | Keys for rotation. The format is `<id>:<base64>` items, separated by commas. |

Make a master key:

```sh
openssl rand -base64 32
```

Use:

```go
ctx := context.Background()
// A service uses the PostgreSQL repository of secrets/postgres. The mock
// keeps the records in memory.
svc := secrets.NewService(exampleRing(), &mock.SecretsRepository{})

if err := svc.Put(ctx, "llm/api-key", []byte("value")); err != nil {
	fmt.Println(err)
	return
}
value, err := svc.Get(ctx, "llm/api-key")
fmt.Println(string(value), err)

names, err := svc.List(ctx, secrets.ListParams{})
fmt.Println(names.Names, err)

_, err = svc.Get(ctx, "missing")
fmt.Println(err)
// Output:
// value <nil>
// [llm/api-key] <nil>
// secrets: not found
```

`exampleRing` is a helper of the example. A service makes the ring with `secrets.NewKeyRing(cfg.Secrets)`, where `cfg.Secrets` is a `secrets.Config` with the tag `envPrefix:"SECRETS__"`. The sample is `ExampleService` in `example_test.go`.

Errors:

- `ErrInvalidConfig` (from `NewKeyRing`): a key is not valid base64 or does not have 32 bytes, an ID does not match the rule, an ID is used two times, the current ID is in the list of previous keys, or a previous key item has no `:`. The text never contains a key.
- `ErrInvalidName`, `ErrEmptyValue`, `ErrTooLarge`, `ErrInvalidLimit`, `ErrInvalidBatchSize`: the input is not valid.
- `ErrNotFound`: no secret has the name.
- `ErrDecrypt`: the authentication failed. The stored data is changed, copied from another row, or sealed with another key. `ErrUnknownKey`: the ring has no key with the key ID of the record. `ErrUnsupportedFormat`: the envelope format is not 1.
- `ErrConflict` (from the repository): the stored envelope changed. `Rewrap` counts it and does not return it.

Rules and limits:

- A name matches `^[a-z0-9][a-z0-9._:/-]{0,199}$`. A value has 1 byte to 64 KiB. `List` gives names only, 100 by default and 1000 at most. It uses the last name of a page as the cursor.
- No span, log record, metric attribute, or error contains a value or a key. A span has the attribute `secret.name`.
- The data ciphertext binds to the name. A ciphertext that is copied to another row does not decrypt.
- The calling service checks the permissions and writes the audit entries.
- A backup holds the encrypted secrets and not the master key. A backup without the master key cannot be decrypted, and a lost master key makes all secrets lost. Keep the master key in a different place from the backup.
- A random 96-bit nonce is safe for far more than the number of `Put` and `Rewrap` calls of a self-hosted install, because each secret has its own data key.

Rotate the master key. A service can run more than one instance, and old and new instances run at the same time during a rolling restart. Thus the rotation uses three deployments:

1. Add the new key `k2` to `PREVIOUS_KEYS` on all instances. `k1` stays current. All instances can now open `k2` envelopes. No instance writes with `k2`.
2. Make `k2` current and move `k1` to `PREVIOUS_KEYS`. During the restart, old instances write with `k1` and new instances write with `k2`. Both can open both.
3. Run `Service.Rewrap` until `Conflicts` and `Failed` are 0. Then delete `k1` from `PREVIOUS_KEYS`.

`Rewrap(ctx, batchSize)` takes a `batchSize` from 1 to 1000 and returns `RewrapResult{Rewrapped, Conflicts, Failed}`. A record that changed during the rewrap counts in `Conflicts`. Run `Rewrap` again. A record that no key of the ring can open counts in `Failed`, and `Rewrap` writes an `error` log record with its name and the kind of the error. Examine each failed record, and do not delete the old key until `Failed` is 0. A service gives its own entry point for `Rewrap`. See [Admin sample](#admin-sample-rotation-and-a-manual-retention-run).

## secrets/postgres

Purpose: the PostgreSQL adapter of `secrets.Repository`, with its embedded migration for the table `platform_secrets`.

Import path: `github.com/techorionai/constellation-platform-go/secrets/postgres`

Environment variables: None.

Use:

```go
ctx := context.Background()

var cfg struct {
	Database clientpg.Config `envPrefix:"DATABASE__"`
	Secrets  secrets.Config  `envPrefix:"SECRETS__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
db, err := clientpg.New(ctx, cfg.Database)
if err != nil {
	log.Fatal(err)
}
defer db.Close()

// Run the secrets migrations with their own migrations table. The pool
// needs MaxConns of 2 or more.
migrator, err := pgmigrate.NewMigrator(db.Pool, secretspg.Migrations(),
	pgmigrate.MigratorOptions{MigrationsTable: secretspg.MigrationsTable})
if err != nil {
	log.Fatal(err)
}
_, err = migrate.Run(ctx, pgmigrate.NewLocker(db.Pool, secretspg.MigrationsTable), migrator,
	migrate.Options{Name: secretspg.MigrationsTable})
if err != nil {
	log.Fatal(err)
}

ring, err := secrets.NewKeyRing(cfg.Secrets)
if err != nil {
	log.Fatal(err)
}
svc := secrets.NewService(ring, secretspg.NewRepository(db.Pool))
if err := svc.Put(ctx, "llm/api-key", []byte("value")); err != nil {
	log.Fatal(err)
}
```

The sample is `ExampleNewRepository` in `example_test.go`.

Errors:

- The repository returns `secrets.ErrNotFound` for `Get` and `Delete` of an unknown name, and `secrets.ErrConflict` for `UpdateEnvelope` when the stored envelope is not the expected one. Other errors wrap the error of the driver. They contain no value, because the table holds ciphertext only.

Rules and limits:

- A service runs `migrate.Run` for its own migrations, and one more time for these migrations, with a separate `Migrator` and `Locker`. The lock name, the migrations table, and `Options.Name` are all `secretspg.MigrationsTable` (`platform_secrets_schema_migrations`). The two sets have different lock keys, and `migrate.duration` shows each set with `migrate.name`. The two sets do not share version numbers.
- `Migrations()` returns the embedded files at the root, as `migrate/postgres.NewMigrator` needs.
- The table has the columns `name` (primary key), `format`, `key_id`, `wrapped_dek`, `nonce`, `ciphertext`, `created_at`, and `updated_at`, and an index on `key_id`.
- Each method gets its connection with `clients/postgres.Conn(ctx, pool)`. Thus `Service.Put` joins the transaction of the caller, if there is one.
- `Upsert` replaces the envelope of an existing name and sets `updated_at`. `UpdateEnvelope` changes the row only if `key_id` and `wrapped_dek` are still the old values.
- A later change to `platform_secrets` follows the expand and contract rule.

## retention

Purpose: delete expired data with background jobs. A `Job` has a name, a `Config`, a default period, and a `Purger`. The `Runner` runs each job in its own goroutine. A `Locker` makes sure that only one instance runs a job at a time.

Import path: `github.com/techorionai/constellation-platform-go/retention`

Environment variables: one set for each job. A service nests one `retention.Config` for each job with `envPrefix:"RETENTION__<JOB>__"`. `<JOB>` is the job name in upper case.

| Variable | Default | Meaning |
| -------- | ------- | ------- |
| `<PREFIX>RETENTION__<JOB>__PERIOD` | None | The age after which data expires, for example `1440h`. Optional. |
| `<PREFIX>RETENTION__<JOB>__INTERVAL` | `1h` | The time between the end of a tick and the start of the next tick. 1 minute or more. |
| `<PREFIX>RETENTION__<JOB>__BATCH_SIZE` | `1000` | The maximum number of items that one `Purge` call deletes. From 1 to 100000. |

Example: `IDENTITY_RETENTION__AUDIT__PERIOD=1440h`.

Use:

```go
runner, err := retention.NewRunner(sampleLocker{}, []retention.Job{{
	Name:          "audit",
	Config:        retention.Config{Interval: time.Hour, BatchSize: 100},
	DefaultPeriod: 60 * 24 * time.Hour,
	Purger:        &samplePurger{left: 250},
}}, retention.RunnerOptions{})
if err != nil {
	fmt.Println(err)
	return
}
n, err := runner.RunOnce(context.Background(), "audit")
fmt.Println(n, err)
// Output: 250 <nil>
```

`sampleLocker` and `samplePurger` do no database work. A service uses the adapters of [retention/postgres](#retentionpostgres). The sample is `ExampleRunner_RunOnce` in `example_test.go`.

To add a retention job: put a `retention.Config` in the config struct with the `envPrefix` of the job, set `DefaultPeriod` in code from `VISION.md` section 15, make a `Purger`, add a `Job` to the runner, and start `Run` after the migrations. The period of a job is `Config.Period` if it is more than 0. Else it is `DefaultPeriod`.

Errors:

- `NewRunner` returns `ErrInvalidJob` (wrong name, nil purger, or nil locker), `ErrInvalidConfig` (from `Config.Validate`), `ErrNoPeriod` (`Period` and `DefaultPeriod` are both 0, or `DefaultPeriod` is negative), and `ErrDuplicateJob`.
- `RunOnce` returns `ErrUnknownJob` for an unknown name. It returns `0, ErrLocked` when another instance has the lock, so an admin tool can tell the operator that the job did not run. `0, nil` means that the job ran and found no expired items.

Rules and limits:

- `Validate` checks `Period >= 0`, `Interval >= 1m`, and `1 <= BatchSize <= 100000`. A `Config` made in code must set `Interval` and `BatchSize`. The defaults come from the environment tags.
- `Run` starts one goroutine for each job and returns nil when the context ends. A job waits a random time from 0 to `Interval / 10`, runs its first tick, and then runs the next tick `Interval` after the end of the previous tick. The jobs are independent. A tick with an error does not stop `Run`. `Run` treats `ErrLocked` as a skipped tick and writes no `error` log record for it.
- A tick takes the lock `retention:<name>`, calls `Purge` with `BatchSize` until it returns less than `BatchSize`, and releases the lock with a new context of 10 seconds, also after an error.
- Each tick makes the span `retention.tick` and records the metrics `retention.deleted`, `retention.duration`, and `retention.last_success`. See [conventions.md](conventions.md#retention-metrics) for the outcome values and the alert rules. A normal stop gives the outcome `canceled` and an `info` log record, not an `error` outcome.
- `RunnerOptions.Clock` and `RunnerOptions.After` are for tests. A test gives an `After` function that returns a channel that the test controls.

## retention/postgres

Purpose: the PostgreSQL adapters of the retention ports. `TablePurger` deletes the expired rows of one table in batches. `Locker` is a session advisory lock that does not wait.

Import path: `github.com/techorionai/constellation-platform-go/retention/postgres`

Environment variables: None.

Use:

```go
ctx := context.Background()

var cfg struct {
	Database       clientpg.Config  `envPrefix:"DATABASE__"`
	AuditRetention retention.Config `envPrefix:"RETENTION__AUDIT__"`
}
if err := config.Load("IDENTITY_", &cfg); err != nil {
	log.Fatal(err)
}
// The pool needs MaxConns of 2 or more. Each tick of a job uses 2
// connections, so leave spare connections for the jobs.
db, err := clientpg.New(ctx, cfg.Database)
if err != nil {
	log.Fatal(err)
}
defer db.Close()

purger, err := retpg.NewTablePurger(db.Pool, retpg.TableSpec{Table: "audit_entries", TimeColumn: "created_at"})
if err != nil {
	log.Fatal(err)
}
locker, err := retpg.NewLocker(db.Pool)
if err != nil {
	log.Fatal(err)
}
runner, err := retention.NewRunner(locker, []retention.Job{{
	Name:          "audit",
	Config:        cfg.AuditRetention,
	DefaultPeriod: 60 * 24 * time.Hour,
	Purger:        purger,
}}, retention.RunnerOptions{})
if err != nil {
	log.Fatal(err)
}
// Run stops and returns when ctx ends.
go func() { _ = runner.Run(ctx) }()
```

The sample is `ExampleNewTablePurger` in `example_test.go`.

Errors:

- `ErrPoolTooSmall` (from `NewLocker`): the pool has `MaxConns` below 2.
- `NewTablePurger` returns an error if a name in `TableSpec` does not match `^[a-z_][a-z0-9_]{0,62}$`, and it runs no SQL.

Rules and limits:

- `TableSpec` has `Schema` (default `public`), `Table`, `TimeColumn`, and `KeyColumn` (default `id`). The adapter quotes the names with `pgx.Identifier`.
- The statement is `DELETE FROM <t> WHERE <key> IN (SELECT <key> FROM <t> WHERE <col> < $1 ORDER BY <col> LIMIT $2) AND <col> < $1`. It uses a key column and not `ctid`, because a `ctid` is unique in one partition only. The statement works on normal tables and on partitioned tables. The outer time condition keeps the rows that are not expired, also when the key is unique only together with the partition key.
- The time column has the type `timestamptz`. The key column is the primary key, or a part of the primary key of a partitioned table. Add an index on the time column.
- A key column that is not unique can delete more rows in one batch than `BatchSize`. The outer time condition keeps all rows that are not expired.
- `Locker` key: the 64-bit FNV-1a hash of `constellation:` plus the name. `TryLock` takes one connection and runs `pg_try_advisory_lock`. If another session has the lock, it releases the connection. The connection stays with the lock until `unlock`. This adapter does not import `migrate/postgres`. It has its own small lock code.
- A tick uses two pool connections at the same time: the lock connection for the full tick, and one connection for each `Purge` call. N jobs whose ticks run at the same time can use 2N connections. Set `MaxConns` with spare connections for the jobs, in addition to the connections for requests.
- The adapters use the pool directly. A retention tick is not part of a caller transaction.
- A connection pooler such as PgBouncer in transaction mode breaks session advisory locks. Retention jobs need a direct connection or a pool in session mode.

## outbox

Purpose: the transactional outbox and the outbox relay. A service writes an event in the same database transaction as the business change. The relay adds the event to the Valkey stream of the service. The package has the writer rules, the relay, and the ports. It imports no database driver.

Import path: `github.com/techorionai/constellation-platform-go/outbox`

Environment variables: None. The service gives `outbox.Config` (`App` and `Types`) and `outbox.RelayOptions` in code.

Use:

```go
// events is outbox/postgres.NewWriter(pool, outbox.Config{...}).
err := tx.WithinTx(ctx, func(ctx context.Context) error {
	// ... the business change ...
	p, _ := auth.PrincipalFromContext(ctx)
	return events.Write(ctx, outbox.Event{
		Type:    "helpdesk.ticket.created",
		Subject: "T-1",
		Data:    map[string]any{"title": "Printer"},
		Actor:   outbox.ActorFromPrincipal(p), // never build the actor from request data
	})
})
```

The samples are `ExampleEventWriter_Write` and `ExampleServiceActor` in `outbox/example_test.go`.

### Writer rules

`Write` checks the rules in this order. A broken rule returns an error that wraps a sentinel error, and no row is written. The events of one call are all written or none is written.

| Order | Rule | Error |
| ----- | ---- | ----- |
| 1 | The context has a transaction. | `ErrNoTransaction` |
| 2 | `Type` matches the EventType pattern of the contract and is in `Config.Types`. | `ErrUnknownEventType` |
| 3 | `Actor.ID` has 1 to 128 characters. `Actor.Type` is a principal type. `Act` and `ActType` are set together. `Act` has 1 to 128 characters. | `ErrInvalidActor` |
| 4 | `Subject` has a maximum of 256 characters. | `ErrInvalidSubject` |
| 5 | `Data` marshals to a JSON object. The CloudEvent in JSON has a maximum of 256 KiB. No string has the character U+0000, because the `jsonb` column rejects it. | `ErrInvalidData`, `ErrEventTooLarge` |

The writer sets `specversion` `1.0`, `id` (a UUIDv7), `source` `/<app>`, `type`, `time` (UTC), `datacontenttype`, `data`, the actor attributes, and `traceparent` from the span in the context.

### Actor rules

- A request handler uses `outbox.ActorFromPrincipal(principal)`. It maps `sub`, the principal type, and `act`.
- An event with no request principal, for example an event of a timer or of a consumer, uses `outbox.ServiceActor(clientID)` with the client ID of the own service client. The attributes are `actor` = the client ID and `actortype` = `service`.
- A consumer does not copy `actor` from the event that it reacts to.

### Relay

`outbox.NewRelay(store, publisher, outbox.RelayOptions{})` makes the relay. `Run(ctx)` loops until `ctx` ends and returns `nil`. `Notify()` wakes the loop with no wait. A service calls `relay.Notify()` in `Transactor.AfterCommit` after a write.

| Option | Default | Limits |
| ------ | ------- | ------ |
| `Interval` | `1s` | `100ms` or more. The wait after an empty batch. |
| `BatchSize` | 100 | 1 to 500. A batch has a maximum of 16 MiB of payload (`MaxBatchBytes`). |
| `PublishTimeout` | `10s` | `1s` to `1m`. The store keeps the row locks while the relay publishes. |
| `Name` | `events` | `^[a-z][a-z0-9_]{0,31}$`. The value of the metric attribute `outbox`. An audit relay uses `audit`. |

- A full batch (by count or by bytes) starts the next tick with no wait.
- After an error, the relay waits from 1 s to 1 min with jitter. `Notify` does not cut this wait. The log record has the error type and not the event data.
- More than one instance can run the relay. A crash after the publish and before the commit publishes the rows again. Delivery is at least once. The order of events is not guaranteed.
- Metrics: `constellation.outbox.published` (counter, `{event}`, attributes `outbox` = the relay name and `outcome` = `ok`, `error` for a publish error, or `db_error` for a database error) and `constellation.outbox.lag` (gauge, `s`, attribute `outbox`, the age of the oldest unpublished row, 0 when there is none). Each instance reports the same lag. An alert uses `max`. The gauge callback has a time limit of 5 s. On an error, it logs at `warn` level and reports no value.
- Span `outbox.relay.publish` for each batch with 1 or more events. Attributes: `constellation.outbox.events` and `outcome`.

## outbox/postgres

Purpose: the PostgreSQL adapter of the outbox ports. It has the table `platform_outbox`, the writer, the store of the relay, and the migrations.

Import path: `github.com/techorionai/constellation-platform-go/outbox/postgres`

Environment variables: None.

Run the migrations before the own migrations of the service. They have their own migrations table `outboxpg.MigrationsTable`:

```go
migrator, err := migratepg.NewMigrator(db.Pool, outboxpg.Migrations(),
	migratepg.MigratorOptions{MigrationsTable: outboxpg.MigrationsTable})
if err != nil {
	return err
}
_, err = migrate.Run(ctx, migratepg.NewLocker(db.Pool, outboxpg.MigrationsTable), migrator,
	migrate.Options{Name: outboxpg.MigrationsTable})
```

- `NewWriter(pool, cfg)` returns the writer. It gets the transaction with `clients/postgres.TxFromContext`. A write outside a transaction returns `outbox.ErrNoTransaction`, because it would break the outbox rule. It inserts all events of one call with one batch.
- `NewStore(pool)` returns the store for `platform_outbox`. `NewStoreFor(pool, table)` returns the store for another table with the same columns, for example `platform_audit_outbox`. The table name must match `^[a-z_][a-z0-9_]{0,62}$`, and the function quotes it. An invalid name returns `outbox.ErrInvalidConfig`. `Process` selects unpublished rows with `FOR UPDATE SKIP LOCKED`, calls the relay function, sets `published_at`, and commits. If the function fails, it rolls back.
- The table has the columns `id`, `event_id` (unique), `type`, `payload` (jsonb, the full CloudEvent), `created_at`, and `published_at`. A later change follows the expand and contract rule.

### Outbox retention

Use the table purger with the time column `published_at`. A row with no `published_at` does not match, so the purger keeps the unpublished rows. The outbox lag gauge shows them. The default period is 3 days. Name the job `outbox`.

```go
purger, err := retentionpg.NewTablePurger(db.Pool, retentionpg.TableSpec{
	Table: outboxpg.Table, TimeColumn: "published_at",
})
```

## streams

Purpose: the names of the event streams, the consumer groups, and the consumer runner. The package has the ports and the logic. It imports no Valkey driver.

Import path: `github.com/techorionai/constellation-platform-go/streams`

Environment variables: None.

- The stream of an app is `events.stream:<app>` (`streams.StreamKey`). Stream keys do not use the `Keyspace` of the service. A service name has no `.`, so no root pattern `~<svc>:*` matches a stream key.
- A stream belongs to a family (`streams.Family`). `streams.Events` (the default) has the prefix `events.stream:`. `streams.Audit` has the prefix `audit.stream:`. `streams.KeyFor(family, app)` returns the key. `StreamKey(app)` equals `KeyFor(Events, app)`. The audit key prefix has a `.` too, so no root pattern `~<svc>:*` matches it. Only the audit service reads audit streams. The Valkey set `audit.apps` (`streams.AuditAppsKey`) lists the registered apps that write an audit stream. Only the provisioner writes it. `streams.AuditIndexKey` (`audit.streams`) is deprecated, and no function reads or writes it.
- A group is named `<app>` or `<app>.<name>` (`streams.GroupName`). `<name>` matches `^[a-z][a-z0-9_]{0,31}$`. `streams.ValidGroup` checks that a group belongs to an app.
- `streams.NewConsumer(group, handler, streams.ConsumerOptions{})` makes the consumer. `Run(ctx)` loops until `ctx` ends and returns `nil`.

```go
group, err := streamsvk.NewGroup(kv.Raw, streamsvk.GroupConfig{App: "billing", Stream: "helpdesk", Group: "billing"})
if err != nil {
	return err
}
consumer, err := streams.NewConsumer(group, func(ctx context.Context, m streams.Message) error {
	// m.Event is the CloudEvent in JSON. Be idempotent by "source" and "id".
	return nil
}, streams.ConsumerOptions{})
if err != nil {
	return err
}
go func() { _ = consumer.Run(ctx) }()
```

The samples are `ExampleStreamKey` and `ExampleGroupName` in `streams/example_test.go`.

| Option | Default | Limits |
| ------ | ------- | ------ |
| `Count` | 50 | 1 to 1000. The messages for one read or claim. |
| `Block` | `5s` | `100ms` to `1m`. |
| `ClaimIdle` | `5m` | `100ms` or more. A pending message that is idle longer can be claimed. |
| `MaxDeliveries` | 10 | 1 to 1000. |
| `NeverDrop` | `false` | If `true`, a message with more than `MaxDeliveries` deliveries is not dropped. Use it for a consumer that must not lose events, for example the audit consumer. |
| `MaxMessageBytes` | 256 KiB | The maximum size of one CloudEvent. A larger message is dropped. One loop holds up to 2 x `Count` messages, so the memory need is about 2 x `Count` x `MaxMessageBytes`. |
| `CleanupInterval` | `1h` | The time between two cleanups of old consumers. |
| `CleanupIdle` | `24h` | The idle time after which a consumer with no pending messages is deleted. |

- Each loop first claims stale messages, then reads new messages. A handler that returns `nil` acknowledges the message. An error leaves the message pending, and a later claim delivers it again. Delivery is at least once with no order. A handler must be idempotent by `source` and `id`.
- A message with more than `MaxDeliveries` deliveries is logged at `error` level, counted with `outcome=dropped`, and acknowledged. The handler does not run. There is no dead letter stream. With `NeverDrop`, the consumer logs the same record, keeps the message pending, and calls the handler again at each claim.
- A message is dropped with `outcome=invalid` and an `error` log record if its `source` is not `/<stream app>`, if its `type` does not start with `<stream app>.`, or if it is larger than `MaxMessageBytes`. A service can write with a raw `XADD` to its own stream only, so this check stops a forged event.
- A pending message that the trim deleted is logged at `warn` level and counted as lost.
- Each start adds a new consumer name. At the end of `Run`, the consumer deletes its own entry if it has no pending messages. Each `CleanupInterval`, it deletes the consumers of its group with no pending messages and an idle time of more than `CleanupIdle`.
- A handler that writes a new event uses `outbox.ServiceActor`. It does not copy `actor` from the received event.
- Span `events.consume` for each message. The span kind is consumer. It starts a new trace and has a link to the context of the `traceparent` of the event (if it is valid). It is not a child of that context. The handler gets the context of this span. Attributes: `constellation.events.stream`, `constellation.events.group`, `constellation.events.type`, `constellation.events.deliveries`, and `outcome` (`ok`, `error`, `dropped`, `invalid`).
- Metrics: `constellation.events.consumer.handled` (counter, `{message}`, attributes `stream`, `group`, `outcome`) and `constellation.events.consumer.lost` (counter, `{message}`, attributes `stream`, `group`).
- The logs and the spans never have the `data` of an event.

## streams/valkey

Purpose: the Valkey adapter of the event streams.

Import path: `github.com/techorionai/constellation-platform-go/streams/valkey`

Environment variables: None. The functions take the raw valkey-go client (`kv.Raw`).

| Function | Purpose |
| -------- | ------- |
| `NewPublisher(c, app, opts...)` | Implements `outbox.Publisher`. One `XADD events.stream:<app> * event <json>` for each payload, in one pipeline. It sets no `MAXLEN`, because retention trims the stream. The option `WithFamily(streams.Audit)` writes to `audit.stream:<app>`. It sends no index command. |
| `NewGroup(c, GroupConfig)` | One consumer of a consumer group. `GroupConfig` has `App` (the own app), `Stream` (the app of the stream), `Family` (default `streams.Events`), `Group`, `Consumer` (default `<host>-<random>`), and `StartID` (`$` by default, or `0`). It refuses a group that is not valid for `App`. |
| `Lag(ctx, c, app, group)` | The age of the oldest message that the group did not acknowledge. 0 if there is none. `ErrNoGroup` if the group does not exist. It reads the event stream. |
| `LagFor(ctx, c, family, app, group)` | The same as `Lag` for the stream of a family. |
| `Groups(ctx, c, app)` | The sorted group names of the stream. An empty list if the stream does not exist. It reads the event stream. |
| `GroupsFor(ctx, c, family, app)` | The same as `Groups` for the stream of a family. |
| `NewTrimPurger(c, app, opts...)` | Implements `retention.Purger`. `XTRIM events.stream:<app> MINID <ms>-0`. The option `WithFamily(streams.Audit)` trims the audit stream. |
| `AuditApps(ctx, c)` | The sorted registered apps that have an audit stream. See the section "Audit streams". |
| `RegisterAuditApp(ctx, c, app)`, `UnregisterAuditApp(ctx, c, app)` | `SADD` or `SREM` of `audit.apps`. Use the client of the provisioner (the Valkey admin). An invalid app gives an error and no command. |
| `ACLSelectors(app, access...)`, `ConsumeStreams(apps...)`, `ConsumeAllStreams()`, `ReadStreams(apps...)` | The text of the ACL selectors for the event streams. See "ACL selectors". They panic if `app` does not match the app name pattern. `NewPublisher` and `NewTrimPurger` also panic for an invalid `app`. |
| `AuditProducerSelectors(app)`, `AuditReaderSelectors()` | The text of the audit ACL selectors. See the section "Audit streams". |

- `Claim` sends `XAUTOCLAIM` and keeps the returned cursor between calls. The cursor starts again at `0-0` when the scan ends. Then it reads the delivery count of each claimed message with `XPENDING`.
- `TrimPurger` uses the exact form of `XTRIM` and deletes all entries that are older than the period in one call. It does not use `PurgeParams.Limit`. It also deletes entries that a group still has pending. The consumer counts them as lost. The default period is 3 days. Name the job `event_stream`.
- A canceled context stops a blocked read.

### ACL selectors

`ACLSelectors(app, access...)` gives the selectors of a service user for the event streams. Each service user keeps `~<svc>:*`. The deploy files copy the text. The options name the streams that the service uses.

| Option | Selector | Use it for |
| ------ | -------- | ---------- |
| None | `(~events.stream:<svc> +xadd +xtrim)` | The producer selector. It is always the first selector. It lets the service write and trim its own stream only. |
| `ConsumeStreams(apps...)` | `(~events.stream:<a> ... <consumer commands>)` | A service that consumes the streams of the named apps. |
| `ConsumeAllStreams()` | `(~events.stream:* <consumer commands>)` | The events service only. It consumes the stream of each registered app. |
| `ReadStreams(apps...)` | `(%R~events.stream:<a> ... +xrange +xinfo\|stream)` | A service that only reads a stream, for example the revocation listener (`ReadStreams("identity")`). |

The consumer commands are `+xreadgroup +xack +xautoclaim +xpending +xinfo|groups +xinfo|stream +xinfo|consumers +xgroup|create +xgroup|createconsumer +xgroup|delconsumer +xrange`.

Text rules: the selectors come in the order producer, consumer, reader. The key patterns of a selector are sorted and have no duplicates. `ConsumeAllStreams()` replaces the patterns of `ConsumeStreams`. A `ReadStreams` app that a consumer pattern covers is not in the reader selector. If no app is left, the reader selector is not in the text. The options panic for an app name that does not match the app name pattern.

The selectors of each service:

```txt
identity: (~events.stream:identity +xadd +xtrim)
audit:    (~events.stream:audit +xadd +xtrim)
helpdesk: (~events.stream:helpdesk +xadd +xtrim) (%R~events.stream:identity +xrange +xinfo|stream)
email:    (~events.stream:email +xadd +xtrim) (%R~events.stream:identity +xrange +xinfo|stream)
events:   (~events.stream:events +xadd +xtrim) (~events.stream:* +xreadgroup +xack +xautoclaim +xpending +xinfo|groups +xinfo|stream +xinfo|consumers +xgroup|create +xgroup|createconsumer +xgroup|delconsumer +xrange)
```

| Service | Option |
| ------- | ------ |
| identity, audit | None |
| helpdesk, email | `ReadStreams("identity")` |
| events | `ConsumeAllStreams()` |

- A service cannot add events to the stream of another app, so it cannot forge events of another app.
- `%R~` gives read access to the key only. A wider command list cannot make a reader write the stream.
- Limit of group isolation: the group name is an argument and not a key, and Valkey ACL has no rule for argument values. The controls are these 3. First, consumer group commands only on the streams that the service consumes. Second, the group name check of `NewGroup`. Third, the handler counter of each group. Only the events service has consumer group commands on `events.stream:*`. Thus no other service can touch the group of a different service on an event stream. If two services consume the same stream, each can acknowledge, claim, or delete a consumer of the group of the other on that stream.
- Limit of `XINFO STREAM`: the command also permits the form `XINFO STREAM <key> FULL`. This form gives the group names, the consumer names, and the pending entry IDs. The ACL cannot limit this argument. The data has no secret, and `XRANGE` already gives the entries.
- `containers.ValkeyACLEvents(access...)` adds the selectors to a test user. It passes the options to `ACLSelectors`. With no option, the test user gets only the producer selector.

#### Upgrade to v0.17.0

Behavior changes. A consumer must check each one.

- `ACLSelectors(app)` with no option returns only the producer selector `(~events.stream:<app> +xadd +xtrim)`. Before, it also gave the consumer group commands and `XRANGE` on all event streams.
- A service that consumes event streams must pass `ConsumeStreams(<apps>)`. The events service must pass `ConsumeAllStreams()`.
- A service that runs the revocation listener must pass `ReadStreams("identity")`. The selector is `(%R~events.stream:identity +xrange +xinfo|stream)`.
- `containers.ValkeyACLEvents()` with no option gives only the producer selector. A test that consumes or reads another stream must pass the options. Else the test gets `NOPERM`.
- `ACLSelectors` and `ValkeyACLEvents` have a variadic parameter. A call with no option still compiles. A function value of the old type does not.
- The deploy files must copy the new text of each service. A running service needs no code change, because the deploy files hold the production ACL.
- `AuditProducerSelectors` and `AuditReaderSelectors` do not change.

### Audit streams

The audit entries go to `audit.stream:<app>`. The audit service reads them with `NewGroup(c, GroupConfig{App: "audit", Stream: app, Family: streams.Audit, Group: "audit"})` and a consumer with `NeverDrop`. The own app of the audit service is `audit`.

Each service user gets the producer selector, besides `ACLSelectors`. Only the audit service user gets the reader selectors. The text is the result of the two functions. The deploy files copy it.

```txt
AuditProducerSelectors("<svc>"):
(~audit.stream:<svc> +xadd +xtrim)

AuditReaderSelectors():
(~audit.stream:* +xreadgroup +xack +xautoclaim +xpending +xinfo|groups +xinfo|stream +xinfo|consumers +xgroup|create +xgroup|createconsumer +xgroup|delconsumer +xrange)
(~audit.apps +sscan)
```

- A service writes only its own audit stream. It cannot read any audit stream, and it has no command on the set `audit.apps`.
- `AuditProducerSelectors` panics if `app` does not match the app name pattern.
- The trusted index: the install refuses `SCAN` for service users, so the audit service finds the streams with the set `audit.apps` (`streams.AuditAppsKey`). Only the provisioner (the Valkey admin) writes the set. No producer can write it, and the reader can only read it with `SSCAN`. The reason: Valkey ACL cannot limit the value of `SADD`, so each producer that could write the index could add forged names. The number of registered apps is the bound on the work of one `AuditApps` call. A `Publish` sends no index command. The option `WithAuditIndexRefresh` and the constant `DefaultAuditIndexRefresh` are deprecated and have no effect.
- The provisioner step: after it makes the producer user of an app, it registers the app with `RegisterAuditApp(ctx, admin, app)` or with `SADD audit.apps <app>` as the admin user. When it deletes the producer user, it removes the app with `UnregisterAuditApp` or `SREM audit.apps <app>`. A producer that is not registered is not found.
- `AuditApps(ctx, c)` reads the set with `SSCAN`, page by page. Only a member that matches the app name pattern and whose stream `audit.stream:<member>` exists (`XINFO GROUPS`, a reply with no entry data) counts as an app. It deletes no member. A registered app with no stream is an app that did not publish yet, and the next call examines it again. The function returns the apps sorted, with a maximum of 1000 (`MaxAuditApps`). The scan reads at most `MaxAuditMembers` (10000) members. If more than 1000 members have a stream, or the scan reaches `MaxAuditMembers` and the set has more, it returns the apps that it found (a maximum of 1000) and `ErrTooManyAuditApps`. The caller logs the error and uses the list. If the set does not exist, it returns an empty list. If the reader has no `+sscan` on `audit.apps` (for example, the selectors of `v0.8.0`), it returns the error `streams: SSCAN audit.apps: <err>` that wraps the `NOPERM` error. It sends no command to `audit.streams`.
- To check the ACL, run these commands. `ACL DRYRUN <producer user> SADD audit.apps x` must return an error. `ACL DRYRUN <reader user> SREM audit.apps x` must return an error. `ACL DRYRUN <reader user> SSCAN audit.apps 0` must return `OK`.
- The trim of an audit stream also removes the entries that the audit service did not read. Use a period that is longer than the longest stop of the audit service. The default is 7 days.
- `containers.ValkeyACLAuditProducer()` and `containers.ValkeyACLAuditReader()` add the selectors to a test user. `containers.RegisterAuditApps(t, admin, apps...)` registers apps in `audit.apps` as the admin user. `containers.AuditIndexMembers(t, admin)` returns the members of `audit.apps`. `containers.SeedAuditIndex` writes only the old set `audit.streams` and the app streams. It does not write `audit.apps`.

#### Upgrade from v0.8.0 to v0.9.0

Do these steps in this order.

1. As the admin user, register each producer: `SADD audit.apps <app>` for each app, or `RegisterAuditApp`.
2. Give the audit service user the transition selectors. They are the reader selectors of `v0.9.0` and the old selector `(~audit.streams +sscan)`. An audit service of `v0.7.0` needs `+sscan` on `audit.streams` until its new image starts. No transition selector has `+srem`.

   ```txt
   (~audit.stream:* +xreadgroup +xack +xautoclaim +xpending +xinfo|groups +xinfo|stream +xinfo|consumers +xgroup|create +xgroup|createconsumer +xgroup|delconsumer +xrange)
   (~audit.apps +sscan)
   (~audit.streams +sscan)
   ```

3. Update the audit service to `v0.9.0`. A `v0.9.0` reader that has no `+sscan` on `audit.apps` gets the error of `AuditApps`, and the audit service counts `apps_error`.
4. Give each producer the transition selectors until all producers use `v0.9.0`. A producer of `v0.7.0` or `v0.8.0` sends `SADD audit.streams` and writes a warning after each error.

   ```txt
   (~audit.stream:<svc> +xadd +xtrim)
   (~audit.streams +sadd)
   ```

5. After all producers and the audit service use `v0.9.0`, use only the selectors of `AuditProducerSelectors` and `AuditReaderSelectors`. Check them with the `ACL DRYRUN` commands above.

An old producer that has `+sadd` on `audit.streams` writes to a set that no function reads. After all producers use `v0.9.0`, you can delete the old set with `DEL audit.streams`. This step is optional, and `platform-go` does not do it.

### Event retention

Add two jobs to the `retention.Runner`, with the default period of 3 days: `outbox` with the table purger of `outbox/postgres`, and `event_stream` with `streamsvk.NewTrimPurger(kv.Raw, app)`. See the startup order for the code. Valkey uses `noeviction`. If the trim stops, `XADD` gets an out of memory error, the relay backs off, and the outbox lag gauge shows the problem.

## audit

Purpose: the producer side of the audit trail. A service writes an audit entry in the same database transaction as its change. A second relay adds the entry to the Valkey stream `audit.stream:<app>`. Only the audit service reads these streams. The package has the entry model, the writer rules, and the ports. It imports no database driver.

Import path: `github.com/techorionai/constellation-platform-go/audit`

Environment variables: None. The service gives `audit.Config` (`App` and `ClientID`) in code. `ClientID` is the client ID of the own service client. It has 1 to 128 characters.

Use:

```go
// w is audit/postgres.NewWriter(pool, audit.Config{App: "helpdesk", ClientID: clientID}).
err := tx.WithinTx(ctx, func(ctx context.Context) error {
	// ... the business change ...
	return w.Write(ctx, audit.Entry{
		Action:  "helpdesk:ticket:write",
		Result:  audit.Success,
		Target:  &audit.Target{Type: "ticket", ID: "T-1"},
		Summary: "Ticket created",
	})
})
```

The sample is `ExampleEntryWriter_Write` in `audit/example_test.go`.

### Writer rules

`Write` checks the rules in this order. A broken rule returns an error that wraps a sentinel error, and no row is written. The entries of one call are all written or none is written.

| Order | Rule | Error |
| ----- | ---- | ----- |
| 1 | The context has a transaction. | `ErrNoTransaction` |
| 2 | `Action` is a permission key (`<app>:<resource>:<verb>`) and starts with `<App>:`. | `ErrInvalidAction` |
| 3 | `Result` is `success`, `denied`, `invalid`, or `failure`. | `ErrInvalidResult` |
| 4 | A set `Target` has a `Type` that matches `^[a-z][a-z0-9_]{0,63}$` and an `ID` of 1 to 256 characters. | `ErrInvalidTarget` |
| 5 | A set `Summary` has 1 to 1024 characters. | `ErrInvalidSummary` |
| 6 | `Details` marshal to JSON of a maximum of 16 KiB. A nil or empty `Details` leaves out `details`. | `ErrInvalidDetails` |
| 7 | The actor follows the actor rules below. | `ErrInvalidActor` |
| 8 | The CloudEvent in JSON has no escaped U+0000, because the `jsonb` column rejects it. | `ErrInvalidText` |
| 9 | The CloudEvent in JSON has a maximum of 64 KiB. | `ErrEntryTooLarge` |

The CloudEvent has `specversion` `1.0`, `id` (a UUIDv7), `source` `/<app>`, `type` `<app>.audit.recorded`, `time` (UTC, milliseconds), `datacontenttype`, the actor attributes, `traceparent` from the span in the context, and `data`. The writer sets the type. The caller does not give it. The audit consumer accepts only types that start with `<stream app>.`.

### Actor rules

- `Entry` has no actor field. The actor is the verified principal in the context (`auth.PrincipalFromContext`), with `act` and `acttype` if the principal has them. A caller cannot replace the verified principal.
- With no principal in the context, the actor is `outbox.ServiceActor(Config.ClientID)`: `actor` is the client ID and `actortype` is `service`. This is the case for a timer, a consumer, or a command line action. To keep the origin of such an action, put it in `Details`, for example `"origin": "cli"`.
- Limit: a request that has no principal, for example a request with a bad token that the service denies, also gets the service as the actor. The audit trail cannot tell this case from the work of the service. The contract has no actor type for an unknown client. For a request, put the origin in `Details`, for example `"origin": "request"` and `"reason": "no principal"`. The field `ipAddress` points to the client. A new actor type needs a change of techorionai/constellation-contracts#20.

### Request metadata

The writer copies three values from the context into `data`. It leaves out a value that does not agree with the contract. It does not refuse the entry, because a bad header must not make each audited change fail.

| Field | Source | Rule |
| ----- | ------ | ---- |
| `requestId` | `requestid.FromContext` | Matches `^[A-Za-z0-9._-]{1,128}$`. |
| `ipAddress` | `clientinfo.FromContext` | A valid address. The writer removes the zone and unmaps an IPv4-mapped IPv6 address. 1 to 45 characters. |
| `userAgent` | `clientinfo.FromContext` | 1 to 512 characters of valid UTF-8 with no U+0000. |

### Other rules

- The writer logs nothing and puts no entry data into spans.
- An entry must have no secret, no token, and no password, in `Summary` and in `Details`.
- The audit entry is a copy of the data of the change. The change is not the audit entry. A denied or invalid request that has no change can still write an entry in its own transaction.

## audit/postgres

Purpose: the PostgreSQL adapter of the audit outbox. It has the table `platform_audit_outbox`, the inserter, the writer constructor, and the migrations.

Import path: `github.com/techorionai/constellation-platform-go/audit/postgres`

Environment variables: None.

Run the migrations before the own migrations of the service. They have their own migrations table `auditpg.MigrationsTable`:

```go
migrator, err := migratepg.NewMigrator(db.Pool, auditpg.Migrations(),
	migratepg.MigratorOptions{MigrationsTable: auditpg.MigrationsTable})
if err != nil {
	return err
}
_, err = migrate.Run(ctx, migratepg.NewLocker(db.Pool, auditpg.MigrationsTable), migrator,
	migrate.Options{Name: auditpg.MigrationsTable})
```

- `NewWriter(pool, cfg)` returns the writer. `NewInserter()` returns the `audit.Inserter`. Both get the transaction with `clients/postgres.TxFromContext`. A write outside a transaction returns `audit.ErrNoTransaction`. The inserter adds all rows of one call with one batch.
- The table has the same columns and indexes as `platform_outbox`. A later change follows the expand and contract rule.
- The audit relay uses the same relay as the events, with another table, another publisher, and another name:

```go
store, err := outboxpg.NewStoreFor(db.Pool, auditpg.Table)
if err != nil {
	return err
}
pub := streamsvk.NewPublisher(kv.Raw, app, streamsvk.WithFamily(streams.Audit))
relay, err := outbox.NewRelay(store, pub, outbox.RelayOptions{Name: "audit"})
```

### Audit retention

Add two jobs to the `retention.Runner`. The default period is 7 days, longer than the 3 days of events. The trim removes pending entries too, so the 7 days give the operator more time to fix a stopped audit service. The audit lag gauge (`constellation.outbox.lag` with `outbox=audit`) shows the problem.

```go
tablePurger, err := retentionpg.NewTablePurger(db.Pool, retentionpg.TableSpec{
	Table: auditpg.Table, TimeColumn: "published_at",
})
// job audit_outbox: tablePurger
// job audit_stream: streamsvk.NewTrimPurger(kv.Raw, app, streamsvk.WithFamily(streams.Audit))
```

The table purger keeps the unpublished rows.

## clientinfo

Purpose: give the client IP address and the user agent of an HTTP request. The audit writer puts them into each entry.

Import path: `github.com/techorionai/constellation-platform-go/clientinfo`

Environment variables: `TRUSTED_PROXIES` is a comma list of CIDR prefixes, for example `10.0.0.0/8,192.168.1.5/32`. The default is empty. Read it with `clientinfo.ConfigFromEnv()`. A bad prefix gives an error that names `TRUSTED_PROXIES`. A service can also put the variable in its own config struct and call `clientinfo.ParseTrustedProxies`.

Use:

```go
cfg, err := clientinfo.ConfigFromEnv()
if err != nil {
	return err
}
handler := clientinfo.Middleware(cfg)(mux)
```

In a handler, `clientinfo.FromContext(ctx)` returns the `Info` (`IP` as `netip.Addr` and `UserAgent`). `clientinfo.ContextWith(ctx, info)` puts an `Info` in a context. A test uses it. The sample is `ExampleMiddleware` in `clientinfo/example_test.go`.

Rules and limits:

- The IP address is the host of `RemoteAddr`.
- When `RemoteAddr` is in `TrustedProxies`, the middleware reads `X-Forwarded-For` from right to left and takes the first address that is not in `TrustedProxies`. A client cannot forge its address, because only addresses that a trusted proxy added count.
- A bad `X-Forwarded-For` item makes the middleware ignore the header. The address is then the host of `RemoteAddr`.
- Before each comparison, the middleware removes the zone and unmaps an IPv4-mapped IPv6 address. This applies to `RemoteAddr` and to each item. Thus `::ffff:10.0.0.5` matches `10.0.0.0/8`.
- With no trusted proxies, the middleware ignores `X-Forwarded-For`.
- The user agent is made valid UTF-8 and cut to 512 characters. An empty user agent is not set.
- An IP address is personal data. The package logs nothing.
- Put the middleware before the handlers that write audit entries. Set only the addresses of the own proxies in `TRUSTED_PROXIES`. A wrong value lets a client forge its IP address.

## requestid

Purpose: give a request ID to each HTTP request, and put it on the response, the span, and the log records.

Import path: `github.com/techorionai/constellation-platform-go/requestid`

Environment variables: None.

Use:

```go
handler := requestid.Middleware()(mux)
```

In a handler, `requestid.FromContext(ctx)` returns the ID.

Other exports:

- `requestid.Header` is the constant `X-Request-ID`, the name of the request ID header.
- `requestid.ContextWithID(ctx, id)` puts a request ID in a context. The middleware uses it. A test uses it to make a context that has a request ID.

Errors: None.

Rules and limits:

- The middleware keeps the header `X-Request-ID` of the request if it matches `^[A-Za-z0-9._-]{1,128}$`. Otherwise it makes a new UUID v7.
- The ID goes in the context, in the response header `X-Request-ID`, on the active span as `http.request.id`, and on the log records as `request.id`.
- A log record gets `request.id` only if the code writes it with the request context, for example with `slog.InfoContext(ctx, ...)`. The log handler of `telemetry` adds the fields. See `telemetry.ContextWithAttrs`.
- The request ID is not a security value. A client can send any ID that matches the pattern. Do not use it for an access decision.
- Put this middleware first, so that the error bodies of `auth` have the `requestId`.

## auth

Purpose: the principal model, the token verification port, the scope checks, and the `net/http` middleware. The package is a port. The adapter is `auth/jwt`.

Import path: `github.com/techorionai/constellation-platform-go/auth`

Environment variables: None. See `auth/jwt` for the verifier settings.

`Principal.App` is the app of a service client. `auth/jwt` sets it from the `app` claim only when `principal_type` is `service`. For another principal type, the verifier ignores the claim and `App` is empty. On a service token, a claim that is not a string or does not match `^[a-z][a-z0-9_]{0,31}$` makes the token invalid. `auth/introspect` gives an empty `App`.

The package also holds the port `auth.TokenSource` for calls to other services, with the errors `ErrNoScopes`, `ErrBadTokenResponse`, `ErrTokenUnavailable`, and `*OAuthError`. `auth.BearerTransport(base, src, audience, scopes...)` is a round tripper that adds `Authorization: Bearer <token>` to a clone of each request. It does not change the request of the caller. A token error stops the request and returns the error. The adapter is `auth/clientcred`.

`auth.ByFormat(jwt, apiToken)` returns a `Verifier` that selects the verifier by the format of the token. A token with the prefix `cpat_` goes to `apiToken`. All other tokens go to `jwt`. The function uses string checks only. If `apiToken` is nil, an API token gives `ErrInvalidToken`. If `jwt` is nil, any other token gives `ErrInvalidToken`.

```go
var jwtVerifier auth.Verifier // *jwt.Verifier
var apiVerifier auth.Verifier // *introspect.Verifier
handler := auth.Middleware(auth.ByFormat(jwtVerifier, apiVerifier))(http.NotFoundHandler())
```

The package also holds the ports `auth.ClientAssertion` (the client ID and a new `private_key_jwt` assertion for each call) and `auth.TokenExchanger` (`Exchange`, see `auth/clientcred`). The adapter `auth/clientcred` implements all three ports of the client side.

Use. The order of the middleware is `requestid`, then `auth.Middleware`, then `auth.RequireScopes` for each route:

```go
var verifier auth.Verifier // for example the verifier of auth/jwt

read := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	_, _ = fmt.Fprintf(w, "hello %s", p.ID)
})
mux := http.NewServeMux()
mux.Handle("GET /tickets", auth.RequireScopes("demo:ticket:read")(read))
handler := requestid.Middleware()(auth.Middleware(verifier)(mux))
```

MFA. Use `RequireMFA` after `RequireScopes` for a sensitive route:

```go
mux.Handle("DELETE /tickets", auth.RequireScopes("demo:ticket:admin")(auth.RequireMFA(5*time.Minute)(read)))
```

If the handler has checks that come first (for example a check of the token type with the status 403), call `CheckMFA` in the handler after these checks. A strict handler returns the generated 401 response of the operation with the header value `auth.MFAChallenge(maxAge)`. A plain handler calls `auth.WriteReauthenticationRequired`:

```go
func remove(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	// ... other checks first ...
	const maxAge = 5 * time.Minute
	if err := auth.CheckMFA(p, maxAge, time.Now()); err != nil {
		auth.WriteReauthenticationRequired(w, r, maxAge)
		return
	}
	// ... the sensitive action ...
}
```

Types:

- `Principal` has `ID`, `Type` (`user`, `agent`, `service`, or `workflow`), `ClientID`, `Scopes`, `Audience`, `Act` (the acting principal, or nil), `TokenType`, `AuthMethods` (the `amr` claim, empty if the token has none), and `AuthTime` (the `auth_time` claim, the zero time if the token has none).
- `Principal.HasMFA` returns true if `AuthMethods` contains `mfa`. It returns false if `Act` is not nil or the token type is `TokenTypeAPI`. It does not check the age of `AuthTime`. A sensitive action must use `auth.CheckMFA` or `auth.RequireMFA`.
- `auth.CheckMFA(p, maxAge, now)` returns nil if the principal shows a fresh MFA login. Else it returns an error that wraps `ErrReauthenticationRequired`.
- `auth.MFAChallenge(maxAge)` returns the value of the `WWW-Authenticate` header of the refusal. `auth.WriteReauthenticationRequired(w, r, maxAge)` writes the 401 refusal.
- `auth.RequireMFA(maxAge)` is the middleware form of `CheckMFA`.
- `Verifier` is the port: `Verify(ctx, token) (Principal, error)`.
- `Principal.HasScopes` and `Principal.MissingScopes` check the scopes.

Errors. `Verify` wraps one of these errors, so `errors.Is` works. The middleware maps them to an HTTP response. The body is `application/problem+json` with the fields `type`, `title`, `status`, `code`, `requestId`, and `traceId` (if a span is active). `detail` never contains the error text of `Verify`.

| Error | HTTP status | `WWW-Authenticate` | Problem `code` | Problem `title` | Metric `outcome` |
| ----- | ----------- | ------------------ | -------------- | --------------- | ---------------- |
| `ErrNoToken` | 401 | `Bearer` | `unauthorized` | `Authentication required` | `no_token` |
| `ErrInvalidToken` | 401 | `Bearer error="invalid_token"` | `unauthorized` | `Authentication required` | `invalid` |
| `ErrExpired` | 401 | `Bearer error="invalid_token"` | `unauthorized` | `Authentication required` | `expired` |
| `ErrWrongIssuer` | 401 | `Bearer error="invalid_token"` | `unauthorized` | `Authentication required` | `wrong_issuer` |
| `ErrWrongAudience` | 401 | `Bearer error="invalid_token"` | `unauthorized` | `Authentication required` | `wrong_audience` |
| `ErrKeysUnavailable` (no keys fetched yet, or the rate limit blocks the refetch for an unknown `kid`) | 503, `Retry-After: 5` | none | `auth_unavailable` | `Authentication unavailable` | `keys_unavailable` |
| `ErrIntrospectionUnavailable` (identity is down, the client is rejected, the response is not valid, identity returned 429, or too many identity calls run) | 503, `Retry-After` from the error (5 if the error has no wait time) | none | `auth_unavailable` | `Authentication unavailable` | `unavailable` |
| Other error | 401 | `Bearer error="invalid_token"` | `unauthorized` | `Authentication required` | `invalid` |
| Missing scope (from `RequireScopes`) | 403 | `Bearer error="insufficient_scope", scope="..."` | `insufficient_scope` | `Missing scopes` | Not counted |
| `ErrReauthenticationRequired` (from `CheckMFA`, `RequireMFA`, or `WriteReauthenticationRequired`) | 401 | `Bearer error="insufficient_user_authentication", error_description="A fresh MFA login is necessary", max_age="<seconds>"` | `reauthentication_required` | `Reauthentication required` | Not counted |

A 403 body also has `missingScopes`, the list of the scopes that the principal lacks.

Rules and limits:

- The scheme `Bearer` is case-insensitive. A request with no header, another scheme, or an empty token gets `ErrNoToken`.
- A request with more than one `Authorization` header gets 401 (`ErrInvalidToken`). The middleware does not choose one header, because another component can read another header.
- `auth.Outcome(err)` returns the value of the metric attribute `outcome` for an error, as in the error map. A nil error gives `ok`. Use it when you count the result of a direct `Verify` call.
- `auth.WithMeterProvider(mp)` sets the meter provider of `auth.Middleware`. The default is the global meter provider. Use it in a test to read the metric.
- `auth.WithResourceMetadata(url)` adds the parameter `resource_metadata="<url>"` to the `WWW-Authenticate` header of each 401 of `auth.Middleware`: `Bearer resource_metadata="<url>"` with no token, and `Bearer error="invalid_token", resource_metadata="<url>"` with a bad token. A 503 does not change. With no option, the headers do not change. The package `mcpserver` sets it.
- `auth.WriteInsufficientScope(ctx, w, required, missing, resourceMetadata)` writes the 403 problem for a missing scope, with `WWW-Authenticate: Bearer error="insufficient_scope", scope="<required>"`. It adds `resource_metadata` if the URL is not empty. `RequireScopes` uses it with no URL.
- The middleware counts each verification in the metric `constellation.auth.verify`. The adapter does not count it, so one request is one count.
- On success, the span gets `enduser.id`, `constellation.principal.type`, `constellation.client.id`, and `constellation.principal.token_type`. The log records get `principal.id`, `principal.type`, `client.id`, and `principal.token_type`. If `Principal.Act` is not nil, the span also gets `constellation.principal.act.id` and `constellation.principal.act.type`, and the log records get `principal.act.id` and `principal.act.type`.
- `Principal.TokenType` is `auth.TokenTypeAccess` (a JWT, also the zero value) or `auth.TokenTypeAPI` (a personal API token). A service can refuse API tokens on a route with `p.TokenType.OrAccess() == auth.TokenTypeAPI`.
- `RequireScopes` fails closed. If the context has no principal (the chain has no `auth.Middleware`), it returns a 500 problem with the code `auth_not_configured`, writes one `error` log record, and does not call the next handler.
- `CheckMFA` refuses in this order: an API token, a principal with `Act`, a principal without `mfa` in `AuthMethods`, a `maxAge` less than 0, and an `AuthTime` that is zero or older than `maxAge`. With `maxAge` 0, it does not check the age.
- The age limit is inclusive: an `auth_time` exactly `maxAge` before `now` passes. `CheckMFA` adds no leeway to `maxAge`. The error text has the reason and is never in a response body.
- `MFAChallenge` gives `max_age` in whole seconds, rounded up. With `maxAge` 0 or less, the value has no `max_age`.
- `RequireMFA` goes after `auth.Middleware` and `auth.RequireScopes`. It fails closed: with no principal in the context, it returns 500 `auth_not_configured`, writes one `error` log record, and does not call the next handler. `RequireMFA` with a `maxAge` less than 0 panics when the service makes the middleware. It is not counted in `constellation.auth.verify`.
- A route that refuses API tokens and agent tokens uses `RequireMFA`, because an API token has no `amr` and a token with `Act` does not satisfy MFA.
- For `insufficient_user_authentication`, a client must not refresh the token. It starts a new login with `max_age`.
- The token is never in a log record, a span, a metric, or an error body.
- The principal comes only from the verified token. Never read it from a header or from baggage.
- Each service checks the audience and the scopes of each request.

## auth/jwt

Purpose: the adapter of `auth.Verifier` for RFC 9068 access tokens. It verifies the tokens locally with the JWKS of the identity service.

Import path: `github.com/techorionai/constellation-platform-go/auth/jwt`

Environment variables: nest `jwt.Config` with `envPrefix:"AUTH__"`.

| Name | Type | Default | Use |
| ---- | ---- | ------- | --- |
| `<PREFIX>AUTH__ISSUER` | string | none | Required. The `iss` claim that the verifier requires. |
| `<PREFIX>AUTH__AUDIENCE` | string | none | Required. The `AppKey` of this service. The `aud` claim must contain it. |
| `<PREFIX>AUTH__JWKS_URL` | string | `<Issuer>/.well-known/jwks.json` | Optional. |
| `<PREFIX>AUTH__REFRESH_INTERVAL` | duration | `10m` | Optional. The time between the background refreshes. |
| `<PREFIX>AUTH__MIN_REFETCH_INTERVAL` | duration | `30s` | Optional. The shortest time between two fetches that an unknown key ID starts. |
| `<PREFIX>AUTH__LEEWAY` | duration | `30s` | Optional. The clock skew that the time claims allow. The value must be 0 to 2 minutes. 0 gives the default. |
| `<PREFIX>AUTH__HTTP_TIMEOUT` | duration | `5s` | Optional. The time limit of one JWKS fetch. |
| `<PREFIX>AUTH__ALLOW_INSECURE_HTTP` | bool | `false` | Optional. Allows the scheme `http` for `ISSUER` and `JWKS_URL`. Use it only for local compose and tests. Never set it in production. |

Use:

```go
var cfg struct {
	Auth jwt.Config `envPrefix:"AUTH__"`
}
if err := config.Load("DEMO_", &cfg); err != nil {
	log.Fatal(err)
}
verifier, err := jwt.New(cfg.Auth)
if err != nil {
	log.Fatal(err)
}
verifier.Start(ctx) // optional background refresh
defer verifier.Close()
handler := auth.Middleware(verifier)(mux)
```

Options of `New`:

- `jwt.WithHTTPClient(c)` sets the HTTP client for the JWKS fetch. The verifier uses a copy of the client that does not follow redirects.
- `jwt.WithClock(now)` sets the clock. A test uses it to move the time.
- `jwt.WithMeterProvider(mp)` sets the meter provider. The default is the global meter provider.

Errors: `New` returns an error that names the variable in each of these cases: `Issuer` or `Audience` is missing, `Issuer` or `JWKSURL` does not use `https` (and `AllowInsecureHTTP` is `false`), `Issuer` or `JWKSURL` is not an `http` or `https` URL, and `Leeway` is negative or more than 2 minutes. `Verify` returns the errors of the `auth` section.

Rules and limits:

- The checks run in this order: compact JWS, `alg` is `ES256` (all other values, also `none`, fail), `typ` is `at+jwt` or `application/at+jwt` (case-insensitive), `kid` is in the key set, signature, `iss`, `aud` (a string or an array), `exp` (required, with `Leeway`), `nbf` and `iat` (with `Leeway`), `sub`, `client_id`, and `principal_type`, each `scope` key matches the `PermissionKey` pattern or is `identity:admin` (the one key with two segments), and `act`.
- A key set accepts a key only if `kty` is `EC`, `crv` is `P-256`, `use` is `sig` or absent, `alg` is `ES256` or absent, `kid` is set, and the key has no private part. Other keys are ignored. A key set with no accepted key is a failed fetch.
- The first `Verify` fetches the JWKS. A service starts when identity is down. Until a fetch works, `Verify` returns `ErrKeysUnavailable`.
- A refresh replaces the full key set. A key that the issuer removed stops working after the next refresh.
- A failed fetch keeps the old keys. A fetch fails on a status other than 200, on a body that is not valid JSON, on a body larger than 64 KiB, and on a key set with no accepted key.
- A token with an unknown `kid` starts one refetch, at most once in `MinRefetchInterval`. Concurrent calls share one fetch. If the rate limit blocks the refetch, `Verify` returns `ErrKeysUnavailable`, and the middleware answers 503 with `Retry-After`. The client can retry. Any caller with an unknown `kid` can start a window of up to `MinRefetchInterval`. A service that rotates keys must publish the new key before it signs tokens with it.
- The JWKS fetch does not follow redirects. A redirect response is a failed fetch (`http_error`).
- `Verify` returns when the context of the caller ends, with an error that wraps `ErrKeysUnavailable` and the context error. The shared fetch continues for the other callers.
- The claim `app` is read only when `principal_type` is `service`. It must be a string that matches `^[a-z][a-z0-9_]{0,31}$`, else the token is invalid. A missing claim gives an empty `Principal.App`. For another principal type, the verifier ignores the claim.
- The claim `amr` must be an array of strings. A missing claim and an empty array give empty `AuthMethods`. The verifier keeps values that it does not know. Another type gives `ErrInvalidToken`. The claim `auth_time` must be a number in the years 1 to 9999 and not more than `Leeway` in the future. A missing claim gives the zero `AuthTime`. Another value gives `ErrInvalidToken`. A `null` value of `amr` gives `ErrInvalidToken`. If the token has `act`, the verifier sets `AuthMethods` to empty and `AuthTime` to the zero time, because contract `v0.5.0` says that a service rejects `amr` and `auth_time` of a token with `act`.
- A time claim (`exp`, `nbf`, `iat`) that is not in the years 1 to 9999 gives `ErrInvalidToken`. The verifier reads claims by their exact names. A claim such as `SCOPE` is not the claim `scope`.
- `Start` is optional. Without it, the cache refreshes only when a token has an unknown `kid`. `Close` ends a running refresh fetch and waits for the loop. A second `Close` does nothing. `Start` after `Close` does nothing. `Verify` after `Close` still uses the cached keys.
- Metric `constellation.auth.jwks.fetch` (counter, unit `{fetch}`) has the attribute `outcome` with the values `ok`, `http_error`, `bad_body`, `too_large`, `no_keys`, and `network_error`.
- Personal API tokens and introspection are in the package `auth/introspect`. Use `auth.ByFormat` to accept both token kinds. This package does not accept a token with the prefix `cpat_`.
- The principal of this package has `TokenType` `auth.TokenTypeAccess`.

## auth/introspect

Purpose: the adapter of `auth.Verifier` for personal API tokens. It sends the token to the introspection endpoint of the identity service (RFC 7662) and keeps the result in an in-memory cache. Use it with `auth.ByFormat` and `auth/jwt`.

Import path: `github.com/techorionai/constellation-platform-go/auth/introspect`

The service client that calls introspection must be a service client with `private_key_jwt`. The identity service gives 401 `invalid_client` to all other callers. `Config.Audience` must be the app of this service client. The adapter gets the client assertion from the port `auth.ClientAssertion`, for example a `*clientcred.Source`. The adapter does not import `auth/clientcred`.

Environment variables (nest `introspect.Config` with `envPrefix:"AUTH__INTROSPECT__"`):

| Field | Variable | Default | Rule |
| ----- | -------- | ------- | ---- |
| `Issuer` | `AUTH__INTROSPECT__ISSUER` | none | Required. `https` unless `AllowInsecureHTTP`. |
| `IntrospectURL` | `AUTH__INTROSPECT__URL` | `<Issuer>/oauth/introspect` | `https` unless `AllowInsecureHTTP`. In Compose it is the internal URL. |
| `Audience` | `AUTH__INTROSPECT__AUDIENCE` | none | Required. The app of the service. |
| `CacheTTL` | `AUTH__INTROSPECT__CACHE_TTL` | `30s` | `1s` to `60s`. |
| `InactiveTTL` | `AUTH__INTROSPECT__INACTIVE_TTL` | `5s` | `0` to `30s`. `0` means no cache for inactive results. |
| `CacheSize` | `AUTH__INTROSPECT__CACHE_SIZE` | `10000` | 100 to 1000000 entries. |
| `InactiveCacheSize` | `AUTH__INTROSPECT__INACTIVE_CACHE_SIZE` | `1000` | 10 to 100000 entries. Used only if `InactiveTTL` is more than 0. |
| `MaxConcurrent` | `AUTH__INTROSPECT__MAX_CONCURRENT` | `16` | 1 to 256 identity calls at the same time. |
| `MaxCallsPerSecond` | `AUTH__INTROSPECT__MAX_CALLS_PER_SECOND` | `20` | 1 to 1000 identity calls each second in one process. |
| `HTTPTimeout` | `AUTH__INTROSPECT__HTTP_TIMEOUT` | `5s` | `1s` to `30s`. |
| `AllowInsecureHTTP` | `AUTH__INTROSPECT__ALLOW_INSECURE_HTTP` | `false` | Use it only for local Compose and tests. |

A `Config` that code builds must set each field that has a default, because the zero value is not in the range. Each error of `New` names the field and the variable.

Use:

```go
var cfg struct {
	Introspect introspect.Config `envPrefix:"AUTH__INTROSPECT__"`
}
var client auth.ClientAssertion // a *clientcred.Source
var jwtVerifier auth.Verifier   // a *jwt.Verifier
apiVerifier, err := introspect.New(cfg.Introspect, client)
verifier := auth.ByFormat(jwtVerifier, apiVerifier)
p, err := verifier.Verify(ctx, "cpat_...")
```

Errors: `auth.ErrInvalidToken` for a token that is not valid, and `auth.ErrIntrospectionUnavailable` when the verifier cannot say if the token is valid. If identity asks for a wait time, the error is an `*auth.UnavailableError`. `auth.RetryAfter(err)` returns the wait time. The middleware maps `ErrIntrospectionUnavailable` to 503. The `Retry-After` header is the wait time in whole seconds, rounded up, from 1 to 60. If the error has no wait time, the header is `5`.

Rules and limits:

- Token format check. A token must be `cpat_` and 43 characters of the base64url alphabet (`A-Z`, `a-z`, `0-9`, `-`, `_`). The length is 48 bytes. Any other value gives `ErrInvalidToken`, the outcome `invalid_format`, and no call to the identity service. If the token format of the contract changes, this adapter must change.
- The cache key is the SHA-256 hash of the token. The cache never holds the raw token. An active result stays in the cache for `min(CacheTTL, exp - now)`. A revoked token works for at most `CacheTTL` (60 s at most). An inactive result goes to a separate cache for `InactiveTTL`, so inactive results cannot remove active entries. Each cache is an LRU with a size limit.
- Concurrent calls for the same token share one request.
- `MaxConcurrent` limits the number of identity calls at the same time. A call that needs a new request, and finds no free slot, returns `ErrIntrospectionUnavailable` with the outcome `overloaded` and is not cached. A valid token that is not in the cache gets 503 for a short time. Tokens in the cache continue to work. A caller with no credential can send random tokens in the correct format. Each token makes at most one identity call, and `MaxConcurrent` limits the load.
- `MaxCallsPerSecond` is a local limit of identity calls each second in one process. The burst is equal to the limit. The verifier examines the positive and the negative cache before the limit. When the limit is full, `Verify` makes no HTTP call and returns `ErrIntrospectionUnavailable` with `auth.RetryAfter` of 1 s and the outcome `overloaded`. The reason is that a caller with no credential can send many random tokens in the correct format, and each new token causes one identity call. Without the limit, these calls can use up the identity budget of the service. The identity limits `introspect_client` and `introspect_ip` count the calls of all instances. Thus `MaxCallsPerSecond` x 60 x the number of service instances must be below `introspect_client` and `introspect_ip` of identity. The default of 20 gives 1200 calls each minute for each instance. It permits 5 instances below a limit of 6000 each minute. If you run more instances, decrease `MaxCallsPerSecond` or increase the identity limits. The limit is one bucket for the whole process. A caller with no credential can send random tokens in the correct format and use all of the bucket. Then a valid token that is not in the cache gets `ErrIntrospectionUnavailable`. Put a per-IP rate limit at the edge (a gateway or an ingress) in front of each route that accepts API tokens.
- A response with status 429, and a response with status 503 and a valid `Retry-After` header, give `ErrIntrospectionUnavailable` with the wait time (outcome `unavailable`) and one `warn` log record each 60 s. The wait time has a maximum of 60 s, the same as the `Retry-After` header of the middleware. The verifier then makes no identity call until the wait time ends. Without a `Retry-After` value on a 429, the wait time is 5 s and `auth.RetryAfter` returns false. A token in the cache still gets its cached result. Any other token gets the unavailable error. A call that the wait time stops is not counted. This wait time is separate from the wait time of the token source, because identity counts the token calls and the introspection calls in different buckets (per client ID and per IP).
- The request is a form POST with `token`, `token_type_hint=api_token`, `client_id`, `client_assertion_type`, and `client_assertion`. It does not follow redirects. The body limit is 64 KiB.
- A network error, a timeout, an HTTP 5xx status with no `Retry-After` value, and the error `temporarily_unavailable` give `ErrIntrospectionUnavailable` (outcome `unavailable`). HTTP 400 or 401 with an OAuth error gives `ErrIntrospectionUnavailable` (outcome `client_rejected`) and one `error` log record. This is a configuration problem, for example a bad client key. Any other status, a body that is too large, and bad JSON give `ErrIntrospectionUnavailable` (outcome `invalid_response`) and one `error` log record. None of these results is cached.
- `active: false` gives `ErrInvalidToken`. For `active: true`, the adapter checks that `token_type` is `api_token`, `aud` is `Config.Audience`, `exp` is in the future, `sub` is not empty, `principal_type` is `user`, and each scope is a valid permission key with the prefix `<Audience>:`. A failed check gives `ErrInvalidToken` (outcome `invalid_response`) and no cache entry. A wrong `aud` also writes one `warn` log record with the expected and the received `aud`.
- Each kind of log record is limited to one record each 60 seconds.
- The principal has `ID` (the user), `Type` `user`, the `Scopes`, `Audience`, and `TokenType` `auth.TokenTypeAPI`.
- No token, hash, or subject goes in a log record, a span, a metric, or an error text.
- Metric `constellation.auth.introspect` (counter, unit `{verification}`) has the attribute `outcome` with the values `active`, `inactive`, `cached_active`, `cached_inactive`, `unavailable`, `client_rejected`, `invalid_response`, `invalid_format`, and `overloaded`. Histogram `constellation.auth.introspect.duration` (unit `s`) records the HTTP call. Span `auth.introspect.request` for each identity call.
- Revoke. `(*Verifier).Forget(tokenID)` removes the cached active result of the API token with this ID and returns true if an entry existed. The ID is the `jti` of the introspection response (RFC 7662). The identity service sets it to the API token ID. The verifier keeps the `jti` with each active entry. A cache hit checks the `jti` against the revoked set and keeps the index item of the entry, so a token in frequent use stays removable. A response with no `jti` stays in the cache for `CacheTTL`, and `Forget` cannot remove it. `Forget` also remembers the ID for `CacheTTL` in a set of 10000 IDs. An introspection call that started before the revoke can return an active result with this ID. `Verify` returns `auth.ErrInvalidToken` for it, and the result does not go into the cache. The identity service stays the source of truth.
- The cache is in memory because each service has its own Valkey ACL user and cannot read the keys of the identity service. Each service instance has its own cache.
- Options: `WithHTTPClient`, `WithClock`, `WithMeterProvider`, and `WithTracerProvider`.

### Revocation listener

The identity service writes the event `identity.api_token.revoked` to the stream `events.stream:identity` when it revokes an API token (VISION 6.3.1). `introspect.NewRevocationListener(v, valkeyClient, cfg, opts...)` makes a listener. `Run(ctx)` reads the stream and calls `v.Forget(data.tokenId)` for each event. It returns `ctx.Err()` when `ctx` ends. Each replica of a service has its own cache, so each replica runs its own listener. The listener uses no consumer group.

Environment variable (nest `introspect.RevocationConfig` with `envPrefix:"AUTH__INTROSPECT__REVOCATION__"`):

| Field | Variable | Default | Rule |
| ----- | -------- | ------- | ---- |
| `PollInterval` | `AUTH__INTROSPECT__REVOCATION__POLL_INTERVAL` | `1s` | `200ms` to `10s`. A `RevocationConfig` that code builds must set it. `Validate` and `NewRevocationListener` check it. |

Use:

```go
var cfg struct {
	Introspect introspect.Config           `envPrefix:"AUTH__INTROSPECT__"`
	Revocation introspect.RevocationConfig `envPrefix:"AUTH__INTROSPECT__REVOCATION__"`
}
apiVerifier, err := introspect.New(cfg.Introspect, client)
listener, err := introspect.NewRevocationListener(apiVerifier, valkeyClient, cfg.Revocation)
go func() { _ = listener.Run(ctx) }() // Start it before the HTTP server.
```

Rules and limits:

- Start `Run` before the HTTP server. At start, the listener gets its position with `XINFO STREAM` (`last-generated-id`), or `0-0` if the stream does not exist. It does not read older entries, because the cache is empty at start. A `Verify` call before the listener has its position can fill the cache, and a revoke in that gap is not seen. `CacheTTL` bounds this delay.
- The listener reads with `XRANGE` and an exclusive start ID, `COUNT 500`, each `PollInterval`. It reads again with no wait when a reply has 500 entries. The ACL of the service user needs `streams/valkey.ReadStreams("identity")`. It gives `XRANGE` and `XINFO STREAM` on `events.stream:identity` and no other command. A user with only the producer selector gets `NOPERM`. The stream IDs come from the clock of the Valkey server.
- The listener handles an entry only when the CloudEvent has the type `identity.api_token.revoked` and the source `/identity`. It ignores other types. An empty or missing `data.tokenId`, and an entry that it cannot parse, give the outcome `bad_entry` and one `warn` log record with the entry ID only. The listener continues. It does not check `data.reason`, and it ignores data fields that it does not know.
- A Valkey error gives a wait with exponential backoff from `PollInterval` to 10 s and a `warn` log record, limited to one each minute. `Verify` does not depend on the listener. If the listener does not run, a revoked token works for `CacheTTL` at most, as without the listener. If the first entry of the stream is newer than the last ID that the listener read, Valkey trimmed the stream and entries can be lost. The listener continues and writes one `warn` log record. It checks this one time each minute at most, and the warning is limited to one each minute.
- Metric `constellation.introspect.revocations` (counter, unit `{event}`) has the attribute `outcome` with the values `forgotten`, `not_cached`, `ignored`, `bad_entry`, and `poll_error`. A `poll_error` counts each failed poll. Alert on a rise of `poll_error`. Span `auth.introspect.revocation.poll` for each poll that has entries, with the attribute `entries`. The logs, the spans, and the metrics have the entry ID at most. They have no token ID, user ID, reason, or token.
- Options: `WithRevocationLogger`, `WithRevocationMeterProvider`, and `WithRevocationTracerProvider`. The defaults are `slog.Default()` and the providers of the verifier.

## auth/clientcred

Purpose: the adapter of `auth.TokenSource`, `auth.TokenExchanger`, and `auth.ClientAssertion`. It gets access tokens with the OAuth client credentials grant and `private_key_jwt` client authentication (RFC 7523). It exchanges a user token for a token for an audience, also for an agent that acts for the user (RFC 8693). It caches the tokens.

Import path: `github.com/techorionai/constellation-platform-go/auth/clientcred`

Environment variables (nest `clientcred.Config` with `envPrefix:"CLIENT__"`):

| Field | Variable | Default | Rule |
| ----- | -------- | ------- | ---- |
| `ID` | `CLIENT__ID` | none | Required. The client ID. |
| `KeyID` | `CLIENT__KEY_ID` | none | Required. The `kid` of the signing key. |
| `PrivateKey` | `CLIENT__PRIVATE_KEY` or `CLIENT__PRIVATE_KEY_FILE` | none | Required. PEM EC P-256 private key (PKCS #8 or SEC 1). |
| `Issuer` | `CLIENT__ISSUER` | none | Required. The issuer URL of the identity service. It is the `aud` of the assertion. |
| `TokenURL` | `CLIENT__TOKEN_URL` | `<Issuer>/oauth/token` | The URL that the service calls. In Compose it is the internal URL. |
| `HTTPTimeout` | `CLIENT__HTTP_TIMEOUT` | `10s` | More than 0. A value of 0 or less is an error. |
| `AllowInsecureHTTP` | `CLIENT__ALLOW_INSECURE_HTTP` | `false` | Optional. Allows the scheme `http` for `Issuer` and `TokenURL`. Use it only for local Compose and tests. Never set it in production. |

`Issuer` and `TokenURL` have different jobs. `Issuer` is the name of the identity service. The identity service accepts only its own issuer URL as the `aud` of an assertion. `TokenURL` is the network address that the service calls. In Compose, `Issuer` can be `http://localhost:8080` and `TokenURL` can be `http://identity:8080/oauth/token`.

Use:

```go
src, err := clientcred.New(cfg.Client)
token, err := src.Token(ctx, "identity", "identity:manifest:publish")
```

Errors: `auth.ErrNoScopes`, `auth.ErrBadTokenResponse`, `auth.ErrTokenUnavailable` (see `auth.RetryAfter`), and `*auth.OAuthError`. `New` returns an error that names the field and the variable if `Issuer` or `TokenURL` (after the default) does not use `https` and `AllowInsecureHTTP` is `false`. A URL that is not an `http` or `https` URL is always an error.

Rules and limits:

- `Token` needs at least one scope. The identity service rejects a request with no scope.
- The cache key is the audience and the sorted scope list. The source uses a cached token until 80 percent of its lifetime passes. After that time, the source tries to get a new token. If this refresh fails and the cached token has not expired, `Token` returns the cached token and no error. After the expiry, `Token` returns the error of the refresh. The next call tries again.
- Each request signs a new assertion with a new `jti`, also a retry by the caller. The assertion has the header `alg=ES256`, `kid`, `typ=JWT`, and the claims `iss`, `sub` (the client ID), `aud` (`Issuer`), `jti`, `iat`, and `exp` (60 seconds).
- Concurrent calls for one key share one request.
- The response body has a limit of 64 KiB. A 200 response with no `access_token`, or with an `expires_in` that is missing, 0, negative, or more than 24 hours, gives `auth.ErrBadTokenResponse`. Nothing goes in the cache.
- A 5xx response, the OAuth error `temporarily_unavailable`, and a network error give `auth.ErrTokenUnavailable`. `Token` does not retry. The caller decides.
- Each 429 response gives `auth.ErrTokenUnavailable` as an `*auth.UnavailableError`, for each OAuth code and for a body that is not JSON. A 503 response with a valid `Retry-After` header does the same. `auth.RetryAfter(err)` returns the wait time of the server. The source then keeps one "not before" time for all audiences and for `Exchange`, because identity counts all token calls of one client ID in one bucket. A 429 with no `Retry-After` value gives a "not before" time of 5 s and `auth.RetryAfter` returns false. Until the time ends, `Token` and `Exchange` make no HTTP call. They return the unexpired cached token of their key, or the `*auth.UnavailableError` with the remaining time. A call that the wait time stops is not counted in the metric. The wait time has a maximum of 60 s, the same as the `Retry-After` header of the middleware. The source writes one `warn` log record each 60 s for a wait time. Use `clientcred.WithLogger` to set the logger. The default is `slog.Default()`. A 503 with no valid `Retry-After` starts no wait time.
- Another OAuth error gives `*auth.OAuthError` with the `error` code.
- The request does not follow redirects.
- The code never logs or records the private key, the assertion, or a token.
- Span `auth.clientcred.token` with the attributes `constellation.client.id` and `constellation.token.audience`. Metric `constellation.auth.token.request` (counter, unit `{request}`) has the attribute `outcome` with the values `ok`, `oauth_error`, `unavailable`, `bad_response`, and `network_error`. A cache hit makes no request and is not counted.
- The source requires `https` for `Issuer` and `TokenURL` unless `AllowInsecureHTTP` is `true`. The assertion and the token go in clear text over `http`.

### Token exchange

`(*Source).Exchange(ctx, auth.ExchangeRequest{SubjectToken, AgentID, Audience, Scopes})` gets a token for a user with the token exchange grant (RFC 8693). `SubjectToken` is the access token of the user. `AgentID` is the ID of the agent that acts for the user. It is empty for a token for the user only. The new token has the audience and the scopes of the request. If `AgentID` is not empty, the new token has the claim `act` with the agent.

```go
tok, err := src.Exchange(ctx, auth.ExchangeRequest{
	SubjectToken: userToken, AgentID: agentID, Audience: "tickets",
	Scopes: []string{"tickets:ticket:read"},
})
```

The client needs the permission `identity:token:exchange` and must be a service client with `private_key_jwt`.

Rules and limits:

- The request form has `grant_type=urn:ietf:params:oauth:grant-type:token-exchange`, `subject_token`, `subject_token_type=urn:ietf:params:oauth:token-type:access_token`, `requested_token_type` (the same URI), `audience`, `scope`, and the client assertion. If `AgentID` is not empty, it also has `actor_token` (the agent ID) and `actor_token_type=urn:constellation:params:oauth:token-type:agent-id`.
- The response must have `issued_token_type` equal to the access token URI, `token_type` `Bearer`, and `expires_in` from 1 second to 15 minutes. Else `Exchange` returns `auth.ErrBadTokenResponse`.
- `Exchange` returns `auth.ErrNoScopes` if `Scopes` is empty, and `auth.ErrInvalidToken` if `SubjectToken` is empty or if a value contains a zero byte. It makes no request in these cases.
- The cache key is the SHA-256 hash of the subject token, the agent ID, the audience, and the sorted scopes, joined with a zero byte. The cache is an LRU with a limit of 10000 entries. The source refreshes at 80 percent of the lifetime. Concurrent calls for one key share one request. If a refresh fails and the cached token has not expired, `Exchange` returns the cached token.
- The cache holds user access tokens in memory under a hashed key. The entries end with the token.
- The code never puts the subject token, the new token, or the agent ID in a span, a log, a metric, or an error text.
- Metric `constellation.auth.token.exchange` (counter, unit `{request}`) has the attribute `outcome` with the values `ok`, `oauth_error`, `unavailable`, `bad_response`, and `network_error`. Span `auth.clientcred.exchange` has the attributes `constellation.auth.client_id`, `constellation.auth.audience`, `constellation.auth.exchange.with_agent` (boolean), and `constellation.auth.outcome`.
- Only `temporarily_unavailable`, an HTTP 429 or 5xx status, and a network error give `auth.ErrTokenUnavailable`. Retry these with backoff, and wait at least `auth.RetryAfter(err)` if it returns true. All other OAuth errors give `*auth.OAuthError`. Do not retry the same request.

Error codes of token exchange (from the contract `OAuth_token`):

| Code | Cause | Action of the caller | Go error |
| ---- | ----- | -------------------- | -------- |
| `invalid_client` (HTTP 401) | The client is not a service client with `private_key_jwt`, or the assertion is not valid. | Change the client configuration. Do not retry. | `*auth.OAuthError` |
| `unauthorized_client` | The client does not have `identity:token:exchange`. | Give the permission to the client. Do not retry. | `*auth.OAuthError` |
| `invalid_request` | A repeated parameter, `actor_token` without `actor_token_type` or the reverse, or a missing required parameter. | This is a bug in the caller or a version mismatch. Do not retry. | `*auth.OAuthError` |
| `unsupported_token_type` | A token type URI is not the access token URI or the agent ID URI. | This is a version mismatch between client and identity. Do not retry. | `*auth.OAuthError` |
| `invalid_grant` | The user token is not valid (expired, not a user access token, has `act`, is an API token, or the user is disabled). Or the agent does not exist, is disabled, or does not belong to the client. The error text is the same for the agent cases. | Get a new user token (the user logs in again), or check the agent registration. Do not retry the same request. | `*auth.OAuthError` |
| `invalid_target` | `audience` is not one app key, or it is `identity`. | Change the audience. Do not retry. | `*auth.OAuthError` |
| `invalid_scope` | A requested scope is not in the granted set. The granted set is the user permissions. With an agent, it is also intersected with the agent permissions. | With an agent, the agent lacks the permission. Start the approval flow of `VISION.md` section 6.6 or ask for less scope. Do not retry the same request. | `*auth.OAuthError` |
| `temporarily_unavailable`, HTTP 429, HTTP 5xx, network error | Identity is not available or limits the requests. | Retry with backoff. Wait for `auth.RetryAfter(err)`. | `auth.ErrTokenUnavailable` |

### Client assertion

`(*Source).ClientID()` and `(*Source).Assertion(ctx)` implement `auth.ClientAssertion`. `Assertion` returns a new `private_key_jwt` assertion for each call, with a new `jti`. The adapter `auth/introspect` uses it.

## clients/identity

Purpose: the client of the identity service API, and the adapter of `manifest.Registry`.

Import path: `github.com/techorionai/constellation-platform-go/clients/identity`

Environment variables (nest `identity.Config` with `envPrefix:"IDENTITY__"`):

| Field | Variable | Default | Rule |
| ----- | -------- | ------- | ---- |
| `URL` | `IDENTITY__URL` | none | Required. The base URL of the identity service. |
| `Timeout` | `IDENTITY__TIMEOUT` | `10s` | More than 0. A value of 0 or less is an error. |
| `AllowInsecureHTTP` | `IDENTITY__ALLOW_INSECURE_HTTP` | `false` | Optional. Allows the scheme `http` for `URL`. Use it only for local Compose and tests. Never set it in production. |

Use:

```go
c, err := identity.New(cfg.Identity, tokenSource, []string{"identity:manifest:publish"})
registry := identity.NewManifestRegistry(c)
```

Errors: `New` returns an error for a missing or wrong `URL`, a `URL` with the scheme `http` when `AllowInsecureHTTP` is `false`, a nil token source, and no scopes. The error names the field and the variable. `ManifestRegistry.Publish` maps the result:

| Result | Error |
| ------ | ----- |
| 200 | `nil` |
| 422 | `*manifest.InvalidError` with the `Problem` codes and fields |
| 401 or 403 | `manifest.ErrDenied` |
| 408, 429, 5xx, network error, `auth.ErrTokenUnavailable` from the token source | `manifest.ErrUnavailable`. With a `Retry-After` value on a 429 or a 503, or with a wait time from the token source, the error is a `*manifest.UnavailableError`. `manifest.RetryAfter(err)` returns the wait time. |
| Other 4xx, for example 400, 404, and 409 | `manifest.ErrRejected` |
| `identity.ErrResponseTooLarge` with a 2xx or another 4xx status | `manifest.ErrRejected`, and `errors.Is(err, identity.ErrResponseTooLarge)` stays true. Do not retry. |
| `identity.ErrResponseTooLarge` with a 401 or 403 status | `manifest.ErrDenied`, and `errors.Is(err, identity.ErrResponseTooLarge)` stays true |
| `identity.ErrResponseTooLarge` with a 408, 429, or 5xx status, for example a proxy error page | `manifest.ErrUnavailable`, and `errors.Is(err, identity.ErrResponseTooLarge)` stays true. Retry with backoff. |
| OAuth error `invalid_client`, `invalid_scope`, or `unauthorized_client` from the token source | `manifest.ErrDenied` |
| Other | `manifest.ErrUnavailable` |

Rules and limits:

- `identity.gen.go` is generated by `oapi-codegen` from `api/openapi/Constellation.Identity.openapi.yaml`. Do not change it by hand.
- The generated HTTP client type is `APIClient`, because the schema `Client` (an OAuth client) uses the name `Client`. Use `ClientWithResponses` in your code.
- The caller gives the scopes. The client asks for the audience `identity`. The package imports the port `auth.TokenSource`, not the adapter `auth/clientcred`.
- The client does not follow redirects, because a redirect target must not get the token.
- The client reads a response body of 1 MiB at most. A larger body gives the error `identity.ErrResponseTooLarge`, which `ManifestRegistry.Publish` maps to `manifest.ErrRejected` for a 2xx or another 4xx status. A 401 or 403 status gives `manifest.ErrDenied`. A 408, 429, or 5xx status gives `manifest.ErrUnavailable`, because a retry can work. A retry of a rejected response with the same limit gets the same body, so do not retry it.

To update the generated client after a contracts release:

1. Copy the 3 files from the new tag: `curl -fsSL -o api/openapi/Constellation.<Name>.openapi.yaml https://raw.githubusercontent.com/techorionai/constellation-contracts/vX.Y.Z/generated/openapi/Constellation.<Name>.openapi.yaml`. `<Name>` is `Identity`, `Events`, and `Email`.
2. Write the tag in `api/openapi/CONTRACTS_VERSION`.
3. Run `go generate ./...`, then `go test ./...`.
4. Commit the OpenAPI files, the version file, and the 3 generated files (`clients/identity/identity.gen.go`, `clients/events/events.gen.go`, and `clients/email/email.gen.go`) together. CI runs `go generate ./... && git diff --exit-code` and fails if the generated file is not current.

## manifest

Purpose: publish the permission manifest of a service to the identity service at startup, and report the result to the readiness check.

Import path: `github.com/techorionai/constellation-platform-go/manifest`

Environment variables: None.

Use:

```go
perms, err := manifest.Load(files, "manifest.json") // files: an embed.FS
publisher := manifest.NewPublisher(identity.NewManifestRegistry(idc), perms)
state := health.NewState(publisher.Checker()) // named "manifest"
go func() { _ = publisher.Run(ctx) }()
```

Place in the startup order: load the manifest and make the publisher before step 4. Give `publisher.Checker()` to `health.NewState` in step 4. Start `publisher.Run(ctx)` in a goroutine in step 6 and do not wait for it. `MarkStarted` does not wait for identity.

`NewPublisher` checks the manifest with `PermissionManifest.Validate`. If the manifest is not valid, `Run` sends no request and returns the error. The checker stays "not ready".

Errors of `Registry.Publish`: `*manifest.InvalidError`, `manifest.ErrDenied`, `manifest.ErrRejected`, and `manifest.ErrUnavailable`. `ErrRejected` is a permanent error: the registry refused the request with a fixed 4xx status, or the response was above the size limit. A retry cannot fix it. `Run` acts on each result:

| Result | Action | Log | Metric `outcome` |
| ------ | ------ | --- | ---------------- |
| Success | Stop. The checker reports "ready". | `info` with the app, the number of permissions, and the number of roles | `ok` |
| `*InvalidError` | Stop with no retry, because the manifest is wrong. `Run` returns the error. The checker stays "not ready". | `error` with the `Problem` codes | `invalid` |
| `ErrRejected` | Stop with no retry, because a retry gives the same result. `Run` returns the error. The checker stays "not ready". | `error` with the error text | `rejected` |
| `ErrDenied` | Retry with backoff. An operator can fix the client config without a restart. | `error` on each attempt, with the error and the wait | `denied` |
| `ErrUnavailable` or another error | Retry with backoff | `warn` on each attempt, with the error and the wait | `unavailable` |
| `ctx` ends | Return `ctx.Err()` | none | none |

Rules and limits:

- The backoff is exponential from 1 second to 1 minute, with jitter. `WithBackoff` changes it.
- If the registry gives a `*manifest.UnavailableError` with a wait time, the publisher waits for the larger value of its backoff and the wait time, up to 5 minutes.
- Metric `constellation.manifest.publish` (counter, unit `{attempt}`) has the attribute `outcome`.
- A service is not ready until identity knows its permissions. It does not stop when identity is down.
- `manifest.Load` reads a JSON file and checks the rules of the identity service: the app key, the app prefix of each permission key, the role permissions that the manifest defines, and no duplicate key. It rejects unknown fields. Call it in a unit test of the service to find a wrong manifest early.
- The package does not import `net/http` or an adapter.

## clients/events

Purpose: the client of the events service API, and the adapter of `eventtypes.Registry`.

Import path: `github.com/techorionai/constellation-platform-go/clients/events`

Environment variables (nest `events.Config` with `envPrefix:"EVENTS__"`):

| Field | Variable | Default | Rule |
| ----- | -------- | ------- | ---- |
| `URL` | `EVENTS__URL` | none | Required. The base URL of the events service. |
| `Timeout` | `EVENTS__TIMEOUT` | `10s` | More than 0. A value of 0 or less is an error. |
| `AllowInsecureHTTP` | `EVENTS__ALLOW_INSECURE_HTTP` | `false` | Optional. Allows the scheme `http` for `URL`. Use it only for local Compose and tests. Never set it in production. |

Use:

```go
c, err := events.New(cfg.Events, tokenSource, []string{"events:event_type:register"})
registry := events.NewEventTypeRegistry(c)
```

A producer asks for the scope `events:event_type:register`. Its service client needs the role `events:producer`. A catalog reader asks for the scope `events:catalog:read`.

Errors: `New` returns an error for a missing or wrong `URL`, a `URL` with the scheme `http` when `AllowInsecureHTTP` is `false`, a nil token source, no scopes, a `Timeout` of 0 or less, and a `WithMaxResponseBytes` value out of range. The error names the field and the variable, or the option. `EventTypeRegistry.Register` maps the result:

| Result | Error |
| ------ | ----- |
| 200 | `eventtypes.Result` and `nil` |
| 413 | `*eventtypes.InvalidError` with the code `content_too_large` |
| 422 | `*eventtypes.InvalidError` with the code and the field errors of the problem, for example `registration_app_mismatch` or `invalid_data_schema` |
| 401 or 403 | `eventtypes.ErrDenied` |
| 408, 429, 5xx, network error, `auth.ErrTokenUnavailable` from the token source | `eventtypes.ErrUnavailable`. With a `Retry-After` value on a 429 or a 503, or with a wait time from the token source, the error is a `*eventtypes.UnavailableError`. `eventtypes.RetryAfter(err)` returns the wait time. |
| Other 4xx, for example 400, 404, and 409 | `eventtypes.ErrRejected` |
| `events.ErrResponseTooLarge` with a 2xx or another 4xx status | `eventtypes.ErrRejected`, and `errors.Is(err, events.ErrResponseTooLarge)` stays true. Do not retry. `eventtypes.Publisher.Run` stops and returns the error. |
| `events.ErrResponseTooLarge` with a 401 or 403 status | `eventtypes.ErrDenied`, and `errors.Is(err, events.ErrResponseTooLarge)` stays true |
| `events.ErrResponseTooLarge` with a 408, 429, or 5xx status, for example a proxy error page | `eventtypes.ErrUnavailable`, and `errors.Is(err, events.ErrResponseTooLarge)` stays true. `eventtypes.Publisher.Run` retries with backoff. |
| OAuth error `invalid_client`, `invalid_scope`, or `unauthorized_client` from the token source | `eventtypes.ErrDenied` |
| Other | `eventtypes.ErrUnavailable` |

Rules and limits:

- `events.gen.go` is generated by `oapi-codegen` from `api/openapi/Constellation.Events.openapi.yaml`. Do not change it by hand.
- The caller gives the scopes. The client asks for the audience `events`. The package imports the port `auth.TokenSource`, not the adapter `auth/clientcred`.
- The client does not follow redirects, because a redirect target must not get the token.
- The client reads a response body of 1 MiB at most. The option `WithMaxResponseBytes(n)` changes the limit. The range is 1 KiB to 64 MiB, and a value out of range gives an error. A catalog page can be many MiB, so a catalog reader sets a larger limit or a small `pageSize`. A larger body gives the error `events.ErrResponseTooLarge`, which `EventTypeRegistry.Register` maps to `eventtypes.ErrRejected` for a 2xx or another 4xx status. A 401 or 403 status gives `eventtypes.ErrDenied`. A 408, 429, or 5xx status gives `eventtypes.ErrUnavailable`, because a retry can work. A retry of a rejected response with the same limit gets the same body, so do not retry it.
- The generated client has the webhook endpoint and webhook delivery operations, for example `WebhookEndpointsListWithResponse` and `WebhookDeliveriesReplayWithResponse`. The package has no wrapper for them. Use the generated methods.
- The update steps of the generated client are the same as for `clients/identity`. Copy both OpenAPI files of the new tag.

## clients/email

Purpose: the client of the email service API. It sends email and reads messages, templates, sender rules, suppressions, and inbound messages. It has 19 operations.

Import path: `github.com/techorionai/constellation-platform-go/clients/email`

Environment variables (nest `email.Config` with `envPrefix:"EMAIL__"`):

| Field | Variable | Default | Rule |
| ----- | -------- | ------- | ---- |
| `URL` | `EMAIL__URL` | none | Required. The base URL of the email service. |
| `Timeout` | `EMAIL__TIMEOUT` | `10s` | More than 0. A value of 0 or less is an error. |
| `AllowInsecureHTTP` | `EMAIL__ALLOW_INSECURE_HTTP` | `false` | Optional. Allows the scheme `http` for `URL`. Use it only for local Compose and tests. Never set it in production. |

Use a template send:

```go
c, err := email.New(cfg.Email, tokenSource, []string{"email:message:send"})
var body email.SendMessageRequest
err = body.FromTemplateSendRequest(email.TemplateSendRequest{
    From:     "no-reply@example.com",
    To:       []email.EmailAddress{"user@example.com"},
    Template: email.TemplateReference{Key: "welcome", Variables: map[string]string{"name": "Ada"}},
})
key := "welcome-user-42"
resp, err := c.MessagesSendWithResponse(ctx, &email.MessagesSendParams{IdempotencyKey: &key}, body)
if err != nil {
    err = email.RequestError(err)
} else {
    err = email.ResponseError(resp.HTTPResponse, resp.Body)
}
```

A content send uses `FromContentSendRequest` with `email.ContentSendRequest{..., Content: email.MessageContent{Subject: "...", Text: "..."}}`.

Errors: `New` returns an error for a missing or wrong `URL`, a `URL` with the scheme `http` when `AllowInsecureHTTP` is `false`, a nil token source, no scopes, a `Timeout` of 0 or less, and a `WithMaxResponseBytes` value out of range.

The generated methods return no error for a 4xx or a 5xx result. `email.ResponseError(resp.HTTPResponse, resp.Body)` returns `nil` for a 2xx status. For other results it returns an `*email.Error` with `Status`, `Code` (the `code` of the problem document), and a sentinel error for `errors.Is`. `email.RequestError(err)` maps the error of a call. `email.RetryAfter(err)` returns the wait time.

| Result | Error |
| ------ | ----- |
| 2xx | `nil` |
| 400, 413 | `email.ErrInvalid` |
| 401, 403 | `email.ErrDenied`. A 401 can come from an old token, so a caller can get a new token and send the request one more time. A 403 is permanent for this token |
| 404 | `email.ErrNotFound` |
| 409 `idempotency_request_in_progress` | `email.ErrIdempotencyInProgress`, with a wait time if `Retry-After` is present |
| Other 409 | `email.ErrConflict` |
| 422 `idempotency_key_reused` | `email.ErrIdempotencyKeyReused` |
| 422 `sender_not_allowed` | `email.ErrSenderNotAllowed` |
| 422 `template_not_found` | `email.ErrTemplateNotFound` |
| 422 `template_variables_invalid` | `email.ErrTemplateVariablesInvalid` |
| Other 422 | `email.ErrInvalid` |
| 408, 429, 5xx | `email.ErrUnavailable`, with a wait time for a 429 or a 503 with `Retry-After` |
| Other 4xx, and 3xx (the client does not follow a redirect) | `email.ErrRejected` |
| Network error, `auth.ErrTokenUnavailable` | `email.ErrUnavailable`, with a wait time if the token source gives one |
| `email.ErrResponseTooLarge` with a 2xx, 3xx, or other 4xx status, or with no status | `email.ErrRejected`, and `errors.Is(err, email.ErrResponseTooLarge)` stays true. Do not retry. Set `WithMaxResponseBytes` |
| `email.ErrResponseTooLarge` with a 401 or 403 status | `email.ErrDenied`, and `errors.Is(err, email.ErrResponseTooLarge)` stays true |
| `email.ErrResponseTooLarge` with a 408, 429, or 5xx status, for example a proxy error page | `email.ErrUnavailable`, and `errors.Is(err, email.ErrResponseTooLarge)` stays true. Retry with backoff. |
| 404 `inbound_message_not_found` or 404 `attachment_not_found` | `email.ErrNotFound`. `Error.Code` has the code. Do not retry a 404 |
| OAuth error `invalid_client`, `invalid_scope`, or `unauthorized_client` from the token source | `email.ErrDenied` |
| `context.Canceled` | An `*email.Error` that wraps `context.Canceled`, not `email.ErrUnavailable`. Do not retry |
| Other request error | `email.ErrUnavailable` |

Rules and limits:

- `email.gen.go` is generated by `oapi-codegen` from `api/openapi/Constellation.Email.openapi.yaml`. Do not change it by hand.
- The caller needs the role `sender`. It has the scopes `email:message:send`, `email:message:read`, and `email:template:read`.
- A principal reads only the messages of its own `app`. The email service deletes a message 24 hours after `sendAt`, so a read then gives 404 `message_not_found`.
- A send needs an `Idempotency-Key` header for a safe retry. Use the same key and the same body for a retry. A different body with the same key gives `email.ErrIdempotencyKeyReused`.
- The caller gives the scopes. The client asks for the audience `email`. The package imports the port `auth.TokenSource`, not the adapter `auth/clientcred`.
- The client does not follow redirects, because a redirect target must not get the token.
- The client reads a response body of 1 MiB at most. The option `WithMaxResponseBytes(n)` changes the limit. The range is 1 KiB to 64 MiB. A template has `text` and `html` of 1 MiB each. JSON escape characters can make the body of a template larger than 2 MiB, up to 12 MiB. A template reader sets a larger limit or a small `pageSize`. A larger body gives the error `email.ErrResponseTooLarge`. The kind of the error comes from the HTTP status of the response, as in the table above. For a too-large error, `Error.Status` is the status of the response, and it can be a 2xx status. A 2xx, 3xx, or fixed 4xx status gives `email.ErrRejected`, and a retry with the same limit gets the same body, so do not retry it. A too-large 400 or 413 response gives `email.ErrRejected`, not `email.ErrInvalid`, because the client did not read the error code. A too-large response has no wait time, so use your own backoff for `email.ErrUnavailable`.
- Inbound messages: the 4 operations `InboundMessagesList`, `InboundMessagesGet`, `InboundMessagesGetRaw`, and `InboundMessagesGetAttachment` read the messages that the email service received. The caller needs the role `inbound_reader`, which has the scope `email:inbound:read`. A reader sees only available messages. A message that is not available, or a message that the service deleted after the 72 hour retention, gives 404 `inbound_message_not_found`. An attachment index that does not exist gives 404 `attachment_not_found`. Do not retry a 404.
- Inbound response limits: a reader of inbound messages sets `WithMaxResponseBytes(64 << 20)`. `InboundMessagesGet` has a maximum of about 30 MiB, because `text` and `html` have 2 MiB each in bytes and JSON escape characters can make each of them 12 MiB. `InboundMessagesGetRaw` has a maximum of 40 MB. `InboundMessagesGetAttachment` is smaller than the raw message.
- Timeout and memory: `Config.Timeout` (default `10s`) includes the read of the full body. A reader of raw messages and attachments sets a larger `EMAIL__TIMEOUT` or uses a second client. The `*WithResponse` methods read the full body into memory. The methods of `Client` give the `*http.Response`, and the caller can stream the body.
- Content types: `InboundMessagesGetRaw` returns `message/rfc822`. `InboundMessagesGetAttachment` returns `application/octet-stream`.
- `from` is a list of 0 to 100 `InboundAddress`. The list is empty if the message has no valid `From` mailbox. Do not trust `from` if `verdicts.dmarc` is not `pass`.
- `verdicts.virus` has the values `pass`, `fail`, `gray`, `none`, and `unavailable`. Do not offer an attachment if `verdicts.virus` is not `pass`.
- `contentType` of an attachment is the type that the sender declared. It is from an unknown sender. Do not use it as the content type of a response.
- Relay of bytes: a consumer that sends the bytes of `InboundMessagesGetRaw` or `InboundMessagesGetAttachment` to a browser sets its own headers. It sets `Content-Type` to a fixed safe value, for example `application/octet-stream`. It sets `X-Content-Type-Options: nosniff` and `Content-Disposition: attachment`. It does not let the server sniff the type, because HTML bytes can then run as a page on the origin of the consumer.
- `text` and `html` have a maximum of 2 MiB in bytes. The content is from an unknown sender. Sanitize `html` before you show it. The HTML sanitize rule of the contract applies to the service output, and the client does not change the data.
- Audit: each read of an inbound message by one of the 4 operations leaves the audit entry `email:inbound_message:read` in the email service. The client has no code for it.
- The client does not check the patterns and length limits of the contract. The service enforces them.
- The email provider is a setting of the email service and not of the caller. The client has no provider type, field, or name.
- The client does not have the operation that an email provider calls to send delivery notifications. A service never calls it.
- `Message.MessageIdHeader` is the `Message-ID` header that the provider sent. It is non-nil only when `Message.SentAt` is non-nil. It is nil in the 202 response of `MessagesSend` before the send. It is also nil for a message with no accepted recipient, for example a `failed` or `suppressed` message. To thread a reply, read it with `MessagesGetWithResponse` after the status `sent` or `partially_sent`. Do not make your own value, because the provider can replace the header.
- The update steps of the generated client are the same as for `clients/identity`. Copy the 3 OpenAPI files of the new tag.

#### Upgrade to v0.18.0

- In `clients/email`, a too-large response now gets its kind from the HTTP status. Before, each too-large response gave `email.ErrRejected`.
- A too-large 401 or 403 response now gives `email.ErrDenied`. A too-large 408, 429, or 5xx response now gives `email.ErrUnavailable`. Other statuses still give `email.ErrRejected`.
- `Error.Status` is now the status of the response for a too-large error. Before, it was 0. The text of the error now has the status.
- A caller that retries on `email.ErrUnavailable` now also retries a too-large proxy error page. Check that your retry has a backoff and a limit.

#### Upgrade to v0.19.0

- The contract copies are at `v0.19.0`. The copies were at `v0.13.0`, so the update also has the contract changes of `v0.14.0` to `v0.18.0`.
- `email.Message` has the new optional field `MessageIdHeader`. See the rules above.
- The generated events client has new webhook endpoint and webhook delivery operations. The package has no wrapper for them. Each name of the old client stays.
- The generated identity client does not change.

## eventtypes

Purpose: hold the event type registration of a service, check it, and register it with the events service at startup. The result goes to the readiness check.

Import path: `github.com/techorionai/constellation-platform-go/eventtypes`

Environment variables: None.

The registration file is JSON. A service embeds it with `//go:embed event-types.json`:

```json
{
  "source": "/helpdesk",
  "app": "helpdesk",
  "eventTypes": [{
    "type": "helpdesk.ticket.created",
    "description": "A ticket was created.",
    "dataSchema": {"type": "object", "properties": {"id": {"type": "string"}}}
  }]
}
```

Use:

```go
reg, err := eventtypes.Load(files, "event-types.json") // files: an embed.FS
publisher := eventtypes.NewPublisher(events.NewEventTypeRegistry(evc), reg)
state := health.NewState(publisher.Checker()) // named "event_types"
go func() { _ = publisher.Run(ctx) }()
writer, err := outboxpg.NewWriter(db.Pool, outbox.Config{App: reg.App, Types: reg.Types()})
```

The file is the only source of the app and the types of the outbox writer.

Place in the startup order: load the file and make the publisher before step 4. Give `publisher.Checker()` to `health.NewState` in step 4. Start `publisher.Run(ctx)` in a goroutine in step 6 and do not wait for it. `MarkStarted` does not wait for the events service.

Checks of `Registration.Validate` and `Load`. Each problem names the rule and the JSON Pointer, and one error has all problems:

- `app` matches `^[a-z][a-z0-9_]*$` with a maximum of 32 characters. `source` is `/<app>`.
- There are 1 to 200 types. Each `type` matches the event type pattern, has a maximum of 128 characters, starts with `<app>.`, and occurs one time.
- Each `description` has 1 to 1024 characters.
- Each `dataSchema` is a JSON object of 64 KiB or less. It compiles as JSON Schema draft 2020-12. A `$schema` value other than draft 2020-12 is an error (`data_schema_draft`). A `pattern` or a `patternProperties` key must compile with Go `regexp` (RE2). A look-ahead gives `data_schema_compile`. The loader reads no URL. The `format` checks are off. The rules of the schema walk are equal to the rules of the events service:
  - The walk goes only into these keywords. One schema: `items`, `additionalItems`, `additionalProperties`, `unevaluatedItems`, `unevaluatedProperties`, `contains`, `propertyNames`, `not`, `if`, `then`, `else`, `contentSchema`. A list of schemas: `allOf`, `anyOf`, `oneOf`, `prefixItems`, `items`. A map of schemas: `properties`, `patternProperties`, `$defs`, `definitions`, `dependentSchemas`. The walk does not go into `const`, `enum`, `default`, `examples`, or an unknown keyword.
  - `data_schema_id`: an examined subschema must not have `$id`. A property with the name `$id` is not an error.
  - `data_schema_depth`: the root has the depth 1. Each step into a member of the keyword lists adds 1. More than 32 levels is an error.
  - `data_schema_ref`: a `$ref` or `$dynamicRef` must start with `#`. A reference to a file, to `http` or `https`, or a relative reference is an error. The target must be an examined subschema, or an `$anchor` or `$dynamicAnchor` of one. A pointer into `const` or into an unknown keyword is an error.
- The encoded registration has a maximum of 4 MiB (`MaxRegistrationBytes`). `Load` refuses unknown fields and data after the object.

Call `Load` on the embedded file in a unit test of the service. A bad file then fails in CI, not at the start in production.

Errors of `Registry.Register`: `*eventtypes.InvalidError`, `eventtypes.ErrDenied`, `eventtypes.ErrRejected`, and `eventtypes.ErrUnavailable`. `Run` acts on each result:

| Result | Action | Log | Metric `outcome` |
| ------ | ------ | --- | ---------------- |
| Success | Stop. The checker reports "ready". | `info` with the app, the `version`, and the `eventTypeCount`. A `warn` if `eventTypeCount` is not the number of types in the file. | `ok` |
| `*InvalidError` | Stop with no retry, because the registration is wrong. `Run` returns the error. The checker stays "not ready". | `error` with the codes | `invalid` |
| `ErrRejected` | Stop with no retry. This includes a response above the size limit with a 2xx or fixed 4xx status. `Run` returns the error. The checker stays "not ready". | `error` with the error text | `rejected` |
| `ErrDenied` | Retry with backoff. An admin can give the role `events:producer` after the start, and the service becomes ready with no restart. | `error` on each attempt | `denied` |
| `ErrUnavailable` or another error | Retry with backoff | `warn` on each attempt | `unavailable` |
| `ctx` ends | Return `ctx.Err()` | none | none |

Rules and limits:

- The backoff is exponential from 1 second to 1 minute, with jitter. `WithBackoff` changes it. The wait is the larger value of the backoff and the `Retry-After` value, with a maximum of 5 minutes.
- The publisher registers one time at each start. It does not register again.
- A new instance of a producer is not ready while the events service is not available. Instances that are ready stay ready, because the checker does not call the events service again.
- No log record and no span attribute has a `dataSchema` or a `description`.
- Metric `constellation.events.register` (counter, unit `{attempt}`) has the attribute `outcome`.
- The package does not import `net/http` or an adapter.

## webhook

Purpose: sign and verify outgoing webhooks with the Standard Webhooks scheme. It also has the retry backoff and the classification of a delivery result.

Import path: `github.com/techorionai/constellation-platform-go/webhook`

- `webhook.GenerateSecret()` returns `whsec_` and the standard base64 of 32 random bytes. `webhook.ParseSecret(s)` accepts `whsec_` and a base64 key of 24 to 64 bytes. It returns `ErrInvalidSecret` for other values. The error text has no secret. `Secret` prints as `webhook.Secret(redacted)` with `%v`, `%#v`, and in `log/slog`. As an unexported field of a struct, it prints only the address of its key holder, not the key bytes.
- `webhook.Sign(id, ts, body, secrets...)` returns the value of the `webhook-signature` header: one `v1,<base64 HMAC-SHA256>` item for each secret, separated by one space, over `<id>.<unix seconds>.<body>`. The `id` must match `^[A-Za-z0-9_-]{1,128}$`. Use more than one secret during the grace time of a secret rotation.
- The constants `webhook.HeaderID` (`webhook-id`), `webhook.HeaderTimestamp` (`webhook-timestamp`), and `webhook.HeaderSignature` (`webhook-signature`) are the header names.
- `webhook.Verify(h, body, now, tolerance, secrets...)` is the receiver side. `webhook.DefaultTolerance` is 5 minutes. It compares with `hmac.Equal` and ignores an item with a version other than `v1`.

| Error | Cause |
| ----- | ----- |
| `ErrMissingHeader` | A header is missing or empty. |
| `ErrTimestamp` | The timestamp is not a decimal integer of Unix seconds, or is outside `now` plus or minus the tolerance. |
| `ErrSignature` | No `v1` signature matches. |

- `webhook.Backoff{Initial, Max}.Next(attempt, rnd)` returns the wait time before a retry. `rnd` returns a value in `[0, 1)`, for example `rand.Float64`. The base is `min(Initial * 2^(attempt-1), Max)`. The result is from 50 % to 100 % of the base. Defaults: `Initial` 5 s and `Max` 1 h. An attempt of less than 1 is attempt 1. A nil `rnd` uses a random value. A NaN value counts as 0.
- `webhook.Classify(status, header, err, now)` returns a `Result` with `Outcome` (`Success`, `Retry`, `Gone`, `Canceled`), `ErrorKind`, and `RetryAfter`. A non-nil `err` gives `Retry` with `egress.Kind(err)`. An `err` that wraps `context.Canceled` (for example at a shutdown) gives `Canceled` with no `ErrorKind`. It is not a failure of the receiver, so the caller does not count it as a failed attempt and does not write a retry error. A 2xx status gives `Success`. A 410 gives `Gone`. A 3xx gives `Retry` with `redirect`. A 429 or a 503 gives `Retry` with `http_status` and reads `Retry-After` (1 s to 1 h). Other statuses give `Retry` with `http_status`. `RetryAfter` 0 means "use the backoff". The caller limits `RetryAfter` to `Backoff.Max`.

```go
sig, err := webhook.Sign(msgID, now, body, current, previous)
req.Header.Set(webhook.HeaderID, msgID)
req.Header.Set(webhook.HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
req.Header.Set(webhook.HeaderSignature, sig)
```

## egress

Purpose: an HTTP client for URLs that a user gives. It refuses internal addresses after DNS resolution, follows no redirect, and uses no proxy.

Import path: `github.com/techorionai/constellation-platform-go/egress`

- `egress.NewClient(policy, options)` returns an `*egress.Client`. It wraps an `http.Client` and has the methods `Do` and `CloseIdleConnections`. The error of `Do` is a `*url.Error` with the scheme and the host only. The path and the query are removed, because a webhook URL can hold a token of the receiver. The error keeps its cause, so `errors.Is` and `egress.Kind` work. The client checks the address before the dial. It resolves the host one time. It refuses each unspecified address (`0.0.0.0/8`, and `::/96` except `::1`, also in the mapped forms) and each numeric host (for example `127.1`, `2130706433`, `0X7F.1`, or `127.1.`) with `ErrAddressRefused` and the metric reason `always`. Then it dials only the checked IP addresses, so there is no second DNS answer. This stops DNS rebinding. The check before the dial is necessary, because on aix, freebsd, windows, openbsd, js, and wasip1 (Go 1.27.4), Go changes a dial to an unspecified address into a dial to a loopback address. If the allow list holds a loopback prefix, the `ControlContext` check alone accepts this address. The dialer also checks the IP of each connection in its `ControlContext` function, for each IP that the dialer tries. This applies the allow list and the private ranges. The `DialTimeout` limit covers the lookup and all dials of one connection. `Transport.Proxy` is `nil`, so `HTTP_PROXY` has no effect. `CheckRedirect` returns `http.ErrUseLastResponse`, so the caller gets the 3xx response. TLS is 1.2 or later with the system roots.
- `egress.Options` fields: `DialTimeout` (5 s), `TLSHandshakeTimeout` (5 s), `Timeout` (15 s, total), `ResponseHeaderTimeout` (10 s), `MaxIdleConns` (100), and `MeterProvider` (default `otel.GetMeterProvider()`). A zero value gives the default.
- `egress.Drain(resp)` reads at most 64 KiB of the body and closes it.
- `egress.CheckURL(raw, policy, allowHTTP)` is the early check, for example when a user creates a webhook. It returns `ErrInvalidURL` for a URL of more than 2048 characters, a URL that does not parse or is not absolute, a scheme other than `https` (or `http` with `allowHTTP`), no host, user info, or a fragment. An IP literal that the policy refuses, and the hosts `localhost`, `ip6-localhost`, `ip6-loopback`, and names under `.localhost`, give `ErrAddressRefused` (the names unless `127.0.0.1` or `::1` is accepted by the policy). The check removes all final dots of the host. A host with a numeric last label that is not a canonical dotted IPv4 address, for example `2130706433`, `0x7f000001`, or `127.1`, gives `ErrInvalidURL`. A host with a non-ASCII character also gives `ErrInvalidURL`, also a valid Unicode DNS name. The caller must give the ASCII (punycode) form of an internationalized name, for example `xn--bcher-kva.example`. The check at connect time is the real protection.
- `egress.Kind(err)` returns `canceled` (the error wraps `context.Canceled`), `timeout`, `address_refused`, `tls`, or `connection`.
- `egress` makes no trace span and adds no `otelhttp` transport, because `otelhttp` writes the full URL in a span attribute and a webhook URL can hold a token of the receiver. The caller can make its own span with no URL.
- `egress` writes no log. An error of `Client.Do` never has the path or the query of the URL.

`Policy` has `AllowPrivate` and `Allowed []netip.Prefix`. `Policy.Check` removes the IPv6 zone, then changes an IPv4-mapped address (`::ffff:0:0/96`), a NAT64 address (`64:ff9b::/96`), and a SIIT address (`::ffff:0:0:0/96`) to the embedded IPv4 address, and applies the rules of the address groups to the result. `Allowed` is matched with this result only, not with the original address.

| Group | Addresses | Rule |
| ----- | --------- | ---- |
| 1. Always refused | `0.0.0.0/8`, `::`, `224.0.0.0/4`, `ff00::/8`, `240.0.0.0/4` and `255.255.255.255`, `::/96`, 6to4 `2002::/16`, Teredo `2001::/32`, `64:ff9b:1::/48`, site-local `fec0::/10`, `100::/64`, `2001::/23`, `3fff::/20`, `5f00::/16`, `192.88.99.0/24`, and the metadata addresses `169.254.169.254`, `fd00:ec2::254`, `100.100.100.200`, `169.254.170.2`, `169.254.170.23`, `fd00:ec2::23`, `192.0.0.192`, and `168.63.129.16` | No setting accepts them. |
| 1. Loopback and link-local | `127.0.0.0/8`, `::1`, `169.254.0.0/16`, `fe80::/10` (without the metadata addresses) | Refused. Only an address in `Allowed` is accepted. `AllowPrivate` does not accept them. |
| 2. Private | `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `100.64.0.0/10`, `fc00::/7`, `198.18.0.0/15`, `192.0.0.0/24`, `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`, `2001:db8::/32` | Refused unless `AllowPrivate` or the address is in `Allowed`. |
| 3. Other | All other addresses | Accepted. |

`Allowed` accepts only loopback, link-local, and group 2 addresses that are not metadata addresses. Thus `Allowed` = `0.0.0.0/0` does not accept `0.0.0.0`, multicast, broadcast, or `240.0.0.0/4`. The metadata list has the credential endpoints of the cloud platforms. `168.63.129.16` is the Azure wire server. It gives credentials and configuration to a virtual machine, so it is on the list like the others. The sources are the OWASP SSRF prevention cheat sheet and the RFC 6890 special-purpose registries.

Metric `constellation.egress.refused` (counter, unit `{connection}`, attribute `reason`: `always` or `private`). It has no host and no URL.

## celexpr

Purpose: compile and run CEL filter expressions with limits.

Import path: `github.com/techorionai/constellation-platform-go/celexpr`

- `celexpr.NewEnv(vars...)` makes an environment with the standard CEL macros and functions only. `celexpr.MapVar(name)` makes a variable of type `map(string, dyn)`. `celexpr.StringVar(name)` makes a string variable.
- `celexpr.Compile(env, expr, limits)` checks `len(expr)` in bytes (`MaxExpressionBytes`, default 4096), then parses with the recursion limit (`MaxRecursion`, default 32) and type-checks. The result type must be `bool` or `dyn`. All errors are `*celexpr.CompileError` with a message of at most 512 characters.
- `Program.Eval(ctx, vars)` runs with the cost limit (`CostLimit`, default 10000) and a time limit (`EvalTimeout`, default `celexpr.DefaultEvalTimeout` of 100 ms). It stops when `ctx` ends. The limit is the shorter of `EvalTimeout` and the deadline of `ctx`. A value of 0 or less gives the default, so the limit is always active. A caller that needs more time sets a larger `EvalTimeout`. A timeout gives an error that wraps `context.DeadlineExceeded`. It returns an error if the result is not `bool` or the expression reads a key that does not exist. Use `has(...)` to test for a key.
- The package writes no log and no metric. The module of the CEL library is `cel.dev/cel-go`.

```go
env, _ := celexpr.NewEnv(celexpr.MapVar("event"))
prg, err := celexpr.Compile(env, `event.type.startsWith("user.")`, celexpr.Limits{})
ok, err := prg.Eval(ctx, map[string]any{"event": eventMap})
```

## mcpserver

Purpose: a built-in MCP server for an application. Each tool declares its scopes. The package checks the token, the scopes, and the arguments of each tool call.

Import path: `github.com/techorionai/constellation-platform-go/mcpserver`

Environment variables: None. The service passes the values in `mcpserver.Config`.

The package uses the official MCP Go SDK. The transport is Streamable HTTP in stateless mode with JSON responses. An instance keeps no session, so more than one instance can run behind a proxy with no session stickiness.

```go
var verifier auth.Verifier // for example auth.ByFormat(jwt, introspect)
s, err := mcpserver.New(mcpserver.Config{
	App: "demo", Name: "demo", Version: "1.0.0", Verifier: verifier,
	ResourceURL:          "https://demo.example.com/mcp",
	AuthorizationServers: []string{"https://identity.example.com"},
	OnRefused: func(ctx context.Context, r mcpserver.Refusal) { /* write a `denied` audit entry */ },
	OnInvalid: func(ctx context.Context, r mcpserver.Refusal) { /* write an `invalid` audit entry */ },
})
err = mcpserver.AddTool(s, mcpserver.ToolSpec{
	Name: "get_item", Description: "Get one item.",
	Scopes: []string{"demo:item:read"}, ReadOnly: true,
}, func(ctx context.Context, p auth.Principal, in getIn) (item, error) { /* run the command */ })
mux.Handle("/mcp", s.Handler())
mux.Handle("/.well-known/oauth-protected-resource/mcp", s.MetadataHandler())
```

Use:

- `mcpserver.New(cfg)` checks the config and returns a server. `App` is the app key. `Verifier` is the token verifier of the service. `ResourceURL` is the public URL of the MCP endpoint. `AuthorizationServers` are the issuers of the tokens.
- `mcpserver.AddTool[In, Out](s, spec, handler)` adds a tool. The handler gets the verified `auth.Principal` and the typed input. It returns an error for a bad spec and does not panic. A bad spec is a scope without the prefix `<app>:`, no scope, no name, a name that exists, or a schema that does not resolve.
- The package infers the input schema and the output schema from the types `In` and `Out`. The inferred schema has types, required properties, and descriptions only. To get `enum`, `maxLength`, or `format`, set `ToolSpec.InputSchema`. A given schema replaces the inferred schema. The tool checks the arguments against the schema that `tools/list` shows.
- Strict arguments. The package refuses a key that the object schema does not name in `properties`, at each object level that the schema describes (also in array items and local `$ref` targets). The field error has the code `unknown_field` and the JSON Pointer of the key. This applies when the schema has `properties` and `additionalProperties` is not set or is `false`. It applies also when the schema is closed with `additionalProperties: false` and has no properties. It is one error for each key, for open and closed schemas. The code `unknown_field` replaces the code `additional_property` of `v0.15.0`. A value nested deeper than 64 levels gives the field error code `too_deep`, and the call is refused. A schema with `additionalProperties` set to `true`, to `{}`, or to a schema keeps its keys. This is for a map type. The package also refuses a key that an object has more than one time (code `duplicate_field`). The field errors have no value of the refused key. A call with such an error gets `invalid_arguments` and runs the `OnInvalid` hook. The reason: `encoding/json` matches the keys of a struct without case, so a key such as `Title` can skip the schema and fill the field `title`.
- Check at registration. `AddTool` checks each object schema that describes a struct of the input type (at the top level, and in nested struct fields, embedded structs, pointers to structs, and slices and arrays of structs). It returns an error that names the tool and the schema location in these cases: (a) a name in `properties` is not equal, with the same case, to the JSON name of a field. (b) `additionalProperties` is not `false` and not unset. (c) the schema has one of the keywords `$dynamicRef`, `patternProperties`, `allOf`, `anyOf`, `oneOf`, `not`, `if`, `then`, `else`, `dependentSchemas`, `dependentRequired`, `propertyNames`, or `unevaluatedProperties`. (d) a `$ref` is not `#`, `#/$defs/<name>`, or `#/definitions/<name>`, for example a JSON pointer or an `$anchor` reference, or it has a cycle, or the schema has `properties`, `additionalProperties`, `items`, `prefixItems`, or another keyword for objects or arrays next to the `$ref`. `AddTool` also checks `prefixItems` and the array form of `items`. (e) the schema of a struct does not have the type `object` (or `object` and `null`). A schema with no type, for example one that has only `allOf`, `anyOf`, or `$dynamicRef`, is refused. (f) the schema of a slice, an array, or a map that has a struct below it (after pointers and `$ref`) has a keyword that is not in the allow list. The key check cannot read the other keywords, so `AddTool` fails closed. This is an allow list, not a deny list, so a keyword that is new or unknown is also refused. The same allow list applies to the schema of a struct. The allowed keywords for each node kind: all nodes can have `$schema`, `$ref` (to a supported target), `$comment`, `$defs`, `definitions`, `title`, `description`, `default`, `examples`, `deprecated`, `readOnly`, `writeOnly`, and `type` (also `["object","null"]` for a pointer). A struct can also have `properties`, `required`, `additionalProperties` (false or unset), `minProperties`, and `maxProperties` (and not `propertyNames`). A slice or an array can also have `items`, `prefixItems`, `minItems`, `maxItems`, and `uniqueItems`. A tuple form (`prefixItems` or the array form of `items`) needs an `items` schema for the other items. A map can also have `additionalProperties` (a schema), `propertyNames`, `required`, `minProperties`, and `maxProperties`. All other keywords are refused with an error that gives the location and the keyword, for example `patternProperties`, `unevaluatedProperties`, `dependentSchemas`, `dependentRequired`, `contains`, `unevaluatedItems`, `additionalItems`, `allOf`, `anyOf`, `oneOf`, `not`, `if`, `then`, `else`, `$dynamicRef`, `$id`, `$anchor`, `enum`, `const`, `contentSchema`, and a keyword that the library does not know. A schema of a scalar field has no new check. For an embedded struct, the check uses the field selection rules of `encoding/json`: the field with the least depth wins. A map type and the type `any` have no check. The inferred schema passes all rules. For a hand-written `InputSchema` of a struct, use the exact JSON names of the fields and close the object with `additionalProperties: false`.
- `s.AddLinkTemplates(set)` adds the resource `constellation://<app>/link-templates` with the MIME type `application/json`. The set follows the model `LinkTemplateSet` of `constellation-contracts`. The call returns an error for a set that breaks the rules of the contract. A read of the resource needs a valid token and no scope.
- `s.Handler()` is the MCP endpoint. `s.MetadataHandler()` is the protected resource metadata of RFC 9728 with `resource`, `authorization_servers`, `scopes_supported` (all tool scopes), and `bearer_methods_supported`. Mount it at `/.well-known/oauth-protected-resource<path of the endpoint>`. It needs no token.
- `Config.AllowedOrigins` lists the values of the `Origin` header that the server accepts. A request with another `Origin` gets 403. A request with no `Origin` passes, because server clients such as Bifrost send none.
- `Config.MaxBodyBytes` limits the request body. The default is 1 MiB. A larger body gets 413. A JSON-RPC batch gets 400.
- `Config.MeterProvider` and `Config.TracerProvider` default to the global providers.

Request flow. `Handler` sets the no-store headers, checks the origin, checks the token with `auth.Middleware` and `auth.WithResourceMetadata`, runs the scope gate, and calls the SDK. The tool wrapper checks the scopes again, checks the arguments, and calls the handler.

Results and errors:

- A success result has `structuredContent` with the output and one text item with the same JSON.
- A handler that returns a `*mcpserver.ToolError` gives a result with `isError` true. The text is the JSON of the error with `code`, `message`, and `fields` (`field` is a JSON Pointer, `code`, `message`). The result has no `structuredContent`.
- Another handler error gives `isError` true with the text `{"code":"internal","message":"internal error"}`. The full error goes to the log.
- A bad argument gives `isError` true with the code `invalid_arguments` and one field error for each bad value. The handler does not run.
- A missing scope on a `tools/call` of a known tool gives HTTP 403 with `WWW-Authenticate: Bearer error="insufficient_scope", scope="...", resource_metadata="..."` and the problem body of `auth.WriteInsufficientScope`. A bad token gives 401 with `resource_metadata` in `WWW-Authenticate`.
- `tools/list` returns all tools. Each tool has its scopes in `_meta` under the key `ai.techorion.constellation/requiredScopes`. The agent gateway uses it.

Hooks. `Config.OnRefused` runs one time for each call that a missing scope refuses. `Config.OnInvalid` runs one time for each call with bad arguments. Both get a `Refusal` with the tool name, the missing scopes (empty for `OnInvalid`), and the arguments. The context has the principal, the request ID, and the span. Use the hooks to write the `denied` and `invalid` audit entries with the target ID from the arguments. A hook must not change `Arguments`. A hook must not write the arguments to a log or a span.

Rules and limits:

- A client asks the identity service for a token with the parameter `audience=<app>`. The identity service does not read the RFC 8707 parameter `resource` yet. The verifier checks that `aud` has the app key.
- All responses of `Handler` have `Cache-Control: no-store` and `Pragma: no-cache`, also 400, 401, 403, 413, and 503.
- The package counts each tool call in `constellation.mcp.tool.calls` and starts the span `mcp.tool`. The arguments and the results go into no log, no span, and no metric.
- For Bifrost, set `allowed_extra_headers: ["authorization"]` on the MCP client, so that the gateway forwards the token of the caller. The server does not pass the token to another service.
- The tool handler uses the same command as the REST handler. A tool does not have its own business rules.

## Admin sample: rotation and a manual retention run

```go
ctx := context.Background()
var (
	svc    *secrets.Service
	runner *retention.Runner
)

// Rotation, step 3: rewrap until Conflicts and Failed are 0.
res, err := svc.Rewrap(ctx, 100)
fmt.Printf("rewrapped=%d conflicts=%d failed=%d\n", res.Rewrapped, res.Conflicts, res.Failed)
if err != nil {
	log.Fatal(err)
}
if res.Conflicts > 0 || res.Failed > 0 {
	fmt.Println("run the command again, and examine the failed records before you remove the old key")
}

// A manual run of one retention job.
n, err := runner.RunOnce(ctx, "audit")
switch {
case errors.Is(err, retention.ErrLocked):
	fmt.Println("another instance runs the job now, so this call did nothing")
case err != nil:
	log.Fatal(err)
default:
	fmt.Printf("deleted %d rows\n", n)
}
```

The sample is `Example_admin` in `example_admin_test.go`. A service gives its own entry point for these calls, for example an admin subcommand.

## Full sample: a command with a transaction, the outbox, and a cache

```go
ctx := context.Background()
var (
	db *postgres.Client
	kv *valkey.Client
)

events, err := outboxpg.NewWriter(db.Pool, outbox.Config{App: "orders", Types: []string{"orders.order.renamed"}})
if err != nil {
	log.Fatal(err)
}
relay, err := outbox.NewRelay(outboxpg.NewStore(db.Pool), streamsvk.NewPublisher(kv.Raw, "orders"), outbox.RelayOptions{})
if err != nil {
	log.Fatal(err)
}
go func() { _ = relay.Run(ctx) }()

repo := orderRepo{pool: db.Pool, events: events}
tx := txpg.NewTransactor(db.Pool)
orders := cache.New[order](cachevk.NewStore(kv), "order")

rename := executor.Func[renameOrder](func(ctx context.Context, p renameOrder) error {
	return tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := repo.rename(ctx, p.ID, p.Name); err != nil {
			return err
		}
		if err := repo.writeOutbox(ctx, p.ID); err != nil {
			return err
		}
		// Delete the cache entry after the commit. Then another request
		// cannot store the old value again before the commit.
		tx.AfterCommit(ctx, func(ctx context.Context) {
			relay.Notify()
			_ = orders.Delete(ctx, p.ID)
		})
		return nil
	}, transaction.Name("rename_order"))
})

// Innermost first: the command, then logging, then tracing.
var cmd executor.Executor[renameOrder] = rename
cmd = decorators.ApplyLoggingNoResult(cmd, "RenameOrder")
cmd = decorators.ApplyTracingNoResult(cmd, "RenameOrder")

if err := cmd.Execute(ctx, renameOrder{ID: "o1", Name: "New name"}); err != nil {
	log.Fatal(err)
}

// A read path uses GetOrLoad.
o, err := orders.GetOrLoad(ctx, "o1", time.Minute, func(ctx context.Context) (order, error) {
	var out order
	err := postgres.Conn(ctx, db.Pool).QueryRow(ctx, `SELECT id, name FROM orders WHERE id = $1`, "o1").Scan(&out.ID, &out.Name)
	return out, err
})
if err != nil {
	log.Fatal(err)
}
log.Print(o.Name)
```

`orderRepo` is a repository adapter. Its methods get the connection with `postgres.Conn(ctx, r.pool)`. `writeOutbox` writes the event with `outbox.Writer` in the transaction of the caller. The actor comes from `outbox.ActorFromPrincipal` with the principal of the request. `relay.Notify()` in `AfterCommit` wakes the relay at once. The sample is `Example_command` in `example_command_test.go`.

## resources/test/containers

Purpose: start PostgreSQL and Valkey containers in tests.

Import path: `github.com/techorionai/constellation-platform-go/resources/test/containers`

Environment variables: None.

Use:

```go
var t testing.TB

pg := containers.Postgres(t)
dbURL, database := pg.NewDatabase(t) // a new database for this test
_, _ = dbURL, database
```

```go
var t testing.TB

v := containers.Valkey(t)
user, password := v.NewACLUser(t, "identity") // an ACL user with the key prefix rule
// containers.ValkeyACLEvents(access...) adds the event stream selectors:
// v.NewACLUser(t, "identity", containers.ValkeyACLEvents())
_, _, _ = v.Address(), user, password
```

In a real test, `t` is the argument of the test function.

Errors: a failed start calls `t.Fatalf`.

Rules and limits:

- Import this package from test code only. It imports `testing`. The `depguard` rule in `.golangci.yml` of this repository enforces it here. Add a similar rule in each service.
- Docker must run.
- Default images: `postgres:18-alpine` and `valkey/valkey:9-alpine`. Use `WithPostgresImage` and `WithValkeyImage` to change them.
- `NewDatabase` makes a database `test_<16 hex>` and drops it at cleanup. Tests in one package can share one container.
- `NewACLUser` uses the rule `containers.ACLRule`. It is the same rule as the sample in the `clients/valkey` section.
- `NewACLUser` takes options. `containers.ValkeyACLEvents(access...)` adds the selectors of `streams/valkey.ACLSelectors` for the prefix of the user and the options. With no option, the user gets only the producer selector.
- `containers.ValkeyACLAuditProducer()` adds the two selectors of `streams/valkey.AuditProducerSelectors` for the prefix of the user. `containers.ValkeyACLAuditReader()` adds the two selectors of `streams/valkey.AuditReaderSelectors`.
- `Stop(ctx)` stops a container before the cleanup.
- `AdminURL()`, `Exec`, `Admin(t)`, and `AdminPassword()` give the superuser access for the setup of a test.

## resources/test/issuer

Purpose: a test token issuer. A service uses it in handler tests, to get real signed tokens and a real JWKS endpoint.

Import path: `github.com/techorionai/constellation-platform-go/resources/test/issuer`

Environment variables: None.

Use:

```go
var t testing.TB

iss := issuer.New(t)
// The test issuer uses http, so the test sets AllowInsecureHTTP.
verifier, err := jwt.New(jwt.Config{
	Issuer: iss.Issuer(), Audience: "demo", JWKSURL: iss.URL(), AllowInsecureHTTP: true,
})
if err != nil {
	t.Fatal(err)
}
token := iss.Mint(t, issuer.Claims{Scope: "demo:ticket:read"})
_, err = verifier.Verify(context.Background(), token)
```

In a real test, `t` is the argument of the test function.

Errors: a failed key generation or signature calls `t.Fatalf`.

Rules and limits:

- `New` makes an ES256 key pair and starts an `httptest` server with `/.well-known/jwks.json`. The server stops at the end of the test.
- `Mint` signs a token. `Claims` has a default for each field. A zero field gives the default. `Extra` sets a claim to any value, and `Remove` removes a claim. `Alg`, `Typ`, and `Kid` change the header. `SigningKey` signs with a key that is not in the JWKS.
- `Alg` values `none`, `HS256`, and `RS256` make forged tokens for the tests of the verifier.
- `Rotate` adds a key and keeps the old keys. `RemoveKey` removes a key from the JWKS and keeps its private key, so a test can still sign with it.
- `SetStatus` and `SetBody` make the endpoint return an error status or a raw body. `Close` stops the server, and a later fetch fails with a network error.
- `KeyIDs()` returns the IDs of all keys, the oldest first. `Fetches()` returns the number of requests that the JWKS endpoint got. `JWK(kid)` returns the public JWK of a key as a map that a test can change and use in `SetBody`.
- `WithClock` sets the clock of the default `iat` and `exp`. Use it with `jwt.WithClock`.
- Import this package from test code only. The `depguard` rule `no-test-helpers-in-production` enforces it.

## resources/test/mock

Purpose: hold the mocks of ports. The package has mocks of `migrate.Locker`, `migrate.Migrator`, `health.Checker`, `cache.Store` (`CacheStore`), `transaction.Transactor` (`Transactor`), `secrets.Repository` (`SecretsRepository`), `retention.Purger` (`RetentionPurger`), `retention.Locker` (`RetentionLocker`), `auth.Verifier` (`Verifier`), `auth.TokenSource` (`TokenSource`), `auth.TokenExchanger` (`TokenExchanger`), `auth.ClientAssertion` (`ClientAssertion`), `manifest.Registry` (`ManifestRegistry`), `eventtypes.Registry` (`EventTypeRegistry`), `outbox.Writer` (`OutboxWriter`), `outbox.Inserter` (`OutboxInserter`), `outbox.Store` (`OutboxStore`), `outbox.Publisher` (`OutboxPublisher`), `audit.Writer` (`AuditWriter`), `audit.Inserter` (`AuditInserter`), and `streams.Group` (`StreamGroup`).

Import path: `github.com/techorionai/constellation-platform-go/resources/test/mock`

Environment variables: None.

Use:

```go
l := &mock.Locker{}
m := &mock.Migrator{UpFunc: func(context.Context) (migrate.Result, error) {
	return migrate.Result{ToVersion: 2, Applied: 2}, nil
}}
res, err := migrate.Run(context.Background(), l, m, migrate.Options{})
fmt.Println(res.Applied, err, l.UnlockCalls())
// Output: 2 <nil> 1
```

Errors: None.

Rules and limits:

- `mock.MFAPrincipal(id, authTime)` returns a user principal with an access token, `AuthMethods` `pwd`, `otp`, and `mfa`, and the given `AuthTime`. Use it with `auth.CheckMFA` in a test.
- A mock replaces a port only in a unit test. A server-side integration test uses a test container and a live dependency.
- Each mock has a function field for each method (`LockFunc`, `UnlockFunc`, `UpFunc`, `CheckFunc`, `VerifyFunc`, `TokenFunc`, `ExchangeFunc`, `AssertionFunc`, `PublishFunc`). If the field is nil, the mock succeeds. The exceptions are `Verifier`, `TokenSource`, `TokenExchanger`, and `ClientAssertion`: if `VerifyFunc` is nil, `Verify` returns `auth.ErrInvalidToken`, if `TokenFunc` or `ExchangeFunc` is nil, `Token` or `Exchange` returns `auth.ErrTokenUnavailable`, and if `AssertionFunc` is nil, `Assertion` returns an error, so a mock that is not set up fails closed. `ClientAssertion.ID` is the value of `ClientID`. Each mock counts its calls (`LockCalls`, `UnlockCalls`, `UpCalls`, `CheckCalls`, `VerifyCalls`, `TokenCalls`, `ExchangeCalls`, `AssertionCalls`, `PublishCalls`).
- `CacheStore` keeps the values in a map and applies `cache.CheckKey`, `cache.CheckTTL`, and `cache.CheckValue`. It has the fields `GetFunc`, `SetFunc`, and `DeleteFunc`, the counts `GetCalls`, `SetCalls`, and `DeleteCalls`, and the helpers `Put`, `Value`, and `TTL`.
- `Transactor` calls `transaction.Resolve`, then calls `fn` without a database transaction. It follows the rules of the adapter for nested calls and `AfterCommit` hooks: the outermost call runs the hooks after `fn` returns nil, and a nested call joins the hooks of the outer call. `BeforeFunc` can return an error before `fn`. `WithinTxCalls` and `CommitCalls` count the calls.
- `SecretsRepository` keeps the records in a map and follows the rules of the PostgreSQL adapter. It has a function field for each method (`UpsertFunc`, `GetFunc`, `DeleteFunc`, `ListNamesFunc`, `ListForRewrapFunc`, `UpdateEnvelopeFunc`), call counters, the parameters of the list calls, and the helpers `Put` and `Record`.
- `RetentionPurger` has `PurgeFunc`, `PurgeCalls`, and `PurgeParams`. `RetentionLocker` acquires the lock by default. `Busy` makes it return `acquired` false, and `TryLockFunc` replaces the method. It counts `TryLockCalls`, `UnlockCalls`, and `LockNames`.
- A mock imports the package of its port. A unit test that imports `resources/test/mock` is in the external test package (`<package>_test`).
