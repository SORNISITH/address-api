# address-api: Saved addresses of users

**[Example](https://sornisith.github.io/example/address-api)**

Users save their addresses once and choose one at the checkout. There is always one default address. Works with SQLite, PostgreSQL and MySQL.

## Configuration

```go
addresses := addressapi.New(addressapi.Config{Router: r, Auth: auth, DB: db.DB, Dialect: string(db.Dialect)})
err := addresses.Init()
```

### Config

| Field | Type | Default |
| --- | --- | --- |
| `DB` | `*sql.DB` | required |
| `Router` | `gin.IRouter` | none = no routes |
| `Auth` | `authapi.Authenticator` | required with `Router` |
| `Dialect` | `string` | `"sqlite"`, `"postgres"`, `"mysql"` |
| `Table` | `string` | `"nz_addresses"` |
| `Prefix` | `string` | `"/api/addresses"` |
| `Country` | `string` | `"Cambodia"`, used when it is empty |
| `Max` | `int` | `20` for each user |
| `Check` | `func(a *Address) error` | none; the error is shown to the user |
| `Logger` | `*slog.Logger` | `slog.Default()` |

## Custom

```go
addressapi.Config{Check: func(a *addressapi.Address) error {
	if a.Province == "" {
		return errors.New("choose a province")
	}
	return nil
}}
authapi.Config{OnDelete: func(ctx context.Context, user authapi.User) error { return addresses.DeleteUser(ctx, user.ID) }}
```

## API

- `addressapi.New(config Config) *Module`, `(m *Module) Init() error`
- `List(ctx, userID) ([]Address, error)`: the default one first
- `Save(ctx, Address) (Address, error)`: new without `ID`
- `Delete(ctx, userID, id) error`, `DeleteUser(ctx, userID) error`
- `addressapi.ErrNotFound`

## Endpoints

| Method | Path | Returns |
| --- | --- | --- |
| `GET` | `/api/addresses` | own addresses |
| `POST` | `/api/addresses` `{"name": "", "phone": "", "line": ""}` | address; `409` too many |
| `PUT` | `/api/addresses/:id` | address; send all fields |
| `DELETE` | `/api/addresses/:id` | `204` |

Fields: `label` `name` `phone` `line` `village` `commune` `district` `province` `country` `postal_code` `map` `default`. `map`: `"11.55640,104.92820"` or empty.
