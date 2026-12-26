// Package addressapi:
//
//	addresses := addressapi.New(addressapi.Config{Router: r, Auth: auth, DB: db.DB, Dialect: string(db.Dialect)})
//	err := addresses.Init()
//
// Routes: GET POST /api/addresses  PUT DELETE /api/addresses/:id
// Custom: Config{Check: onlyCambodia, Max: 5}
package addressapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	authapi "github.com/SORNISITH/auth-api"
	"github.com/gin-gonic/gin"
)

// Address [Public]: one address of a user.
type Address struct {
	ID         string `json:"id"`
	UserID     string `json:"-"`
	Label      string `json:"label"` // "Home"
	Name       string `json:"name"`  // required
	Phone      string `json:"phone"` // required
	Line       string `json:"line"`  // required, "House 12, Street 271"
	Village    string `json:"village"`
	Commune    string `json:"commune"`
	District   string `json:"district"`
	Province   string `json:"province"`
	Country    string `json:"country"`
	PostalCode string `json:"postal_code"`
	Map        string `json:"map"` // "11.55640,104.92820", latitude and longitude, or ""
	Default    bool   `json:"default"`
}

// Config [Public]: settings and dependencies.
type Config struct {
	Router  gin.IRouter            // r, or nil -> no routes
	Auth    authapi.Authenticator  // required with Router
	DB      *sql.DB                // required
	Dialect string                 // "sqlite" (default) | "postgres" | "mysql"
	Table   string                 // "nz_addresses" (default)
	Prefix  string                 // "/api/addresses" (default)
	Country string                 // "Cambodia" (default), used when it is empty
	Max     int                    // 20 (default), addresses of one user
	Check   func(a *Address) error // own rules, the error is shown to the user
	Logger  *slog.Logger           // slog.Default() (default)
}

// Module [Public]: saves addresses of users.
type Module struct {
	config Config
	// shortcut: one process only, two servers can pass Max together; then lock in the database.
	saving sync.Mutex
}

// Error [Public]: a message for the user with its HTTP status.
type Error struct {
	Status  int
	Message string
}

// Error [Public]: returns the message.
func (e *Error) Error() string { return e.Message }

// ErrNotFound [Public]: the user does not have this address.
var ErrNotFound error = &Error{http.StatusNotFound, "address not found"}

var mapPoint = regexp.MustCompile(`^(-?\d{1,2}(\.\d{1,7})?,-?\d{1,3}(\.\d{1,7})?)?$`)

var tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,50}$`)

// New [Public]: creates the module.
func New(config Config) *Module {
	if config.Dialect == "" {
		config.Dialect = "sqlite"
	}
	if config.Table == "" {
		config.Table = "nz_addresses"
	}
	if config.Prefix == "" {
		config.Prefix = "/api/addresses"
	}
	if config.Country == "" {
		config.Country = "Cambodia"
	}
	if config.Max <= 0 {
		config.Max = 20
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Module{config: config}
}

// Init [Public]: creates the table and mounts the routes.
func (m *Module) Init() error {
	c := m.config
	if c.DB == nil || c.Router != nil && c.Auth == nil {
		return errors.New("address-api: DB is required, and Auth with Router")
	}
	if !tableName.MatchString(c.Table) {
		return fmt.Errorf("address-api: wrong Table %q", c.Table)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Owner first in the key, so the list of one user is fast.
	if _, err := m.exec(ctx, c.DB, "CREATE TABLE IF NOT EXISTS {t} (user_id VARCHAR(191) NOT NULL, id VARCHAR(40) NOT NULL, label VARCHAR(200) NOT NULL, name VARCHAR(200) NOT NULL, phone VARCHAR(200) NOT NULL, line VARCHAR(200) NOT NULL, village VARCHAR(200) NOT NULL, commune VARCHAR(200) NOT NULL, district VARCHAR(200) NOT NULL, province VARCHAR(200) NOT NULL, country VARCHAR(200) NOT NULL, postal_code VARCHAR(200) NOT NULL, is_default INTEGER NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (user_id, id))"); err != nil {
		return fmt.Errorf("address-api: create table: %w", err)
	}
	// Tables from before the map have no column for it.
	if _, err := m.exec(ctx, c.DB, "UPDATE {t} SET map_point = '' WHERE 1 = 0"); err != nil {
		if _, err := m.exec(ctx, c.DB, "ALTER TABLE {t} ADD COLUMN map_point VARCHAR(50) NOT NULL DEFAULT ''"); err != nil {
			return fmt.Errorf("address-api: add the map: %w", err)
		}
	}
	if c.Router != nil {
		r := c.Router.Group(c.Prefix, c.Auth.RequireAuth())
		r.GET("", m.handleList)
		r.POST("", m.handleSave)
		r.PUT("/:id", m.handleSave)
		r.DELETE("/:id", m.handleDelete)
	}
	return nil
}

// List [Public]: returns the addresses of a user, the default one first.
func (m *Module) List(ctx context.Context, userID string) ([]Address, error) {
	return m.list(ctx, m.config.DB, userID)
}

// Save [Public]: creates an address, or changes it when ID is set; the first one is the default.
func (m *Module) Save(ctx context.Context, a Address) (Address, error) {
	if err := m.check(&a); err != nil {
		return a, err
	}
	m.saving.Lock()
	defer m.saving.Unlock()
	err := m.tx(ctx, func(tx *sql.Tx) error {
		all, err := m.list(ctx, tx, a.UserID)
		if err != nil {
			return err
		}
		exists := false
		for _, old := range all {
			if old.ID == a.ID {
				exists = true
				a.Default = a.Default || old.Default // choose another default, there is always one
			}
		}
		if a.ID != "" && !exists {
			return ErrNotFound
		}
		if !exists && len(all) >= m.config.Max {
			return &Error{http.StatusConflict, fmt.Sprintf("the limit is %d addresses, delete one first", m.config.Max)}
		}
		if a.Default = a.Default || len(all) == 0; a.Default {
			if _, err := m.exec(ctx, tx, "UPDATE {t} SET is_default = 0 WHERE user_id = ?", a.UserID); err != nil {
				return err
			}
		}
		isDefault := 0
		if a.Default {
			isDefault = 1
		}
		if exists {
			_, err = m.exec(ctx, tx, "UPDATE {t} SET label = ?, name = ?, phone = ?, line = ?, village = ?, commune = ?, district = ?, province = ?, country = ?, postal_code = ?, map_point = ?, is_default = ? WHERE user_id = ? AND id = ?",
				a.Label, a.Name, a.Phone, a.Line, a.Village, a.Commune, a.District, a.Province, a.Country, a.PostalCode, a.Map, isDefault, a.UserID, a.ID)
			return err
		}
		a.ID = strings.ToLower(rand.Text())
		_, err = m.exec(ctx, tx, "INSERT INTO {t} (user_id, id, label, name, phone, line, village, commune, district, province, country, postal_code, map_point, is_default, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			a.UserID, a.ID, a.Label, a.Name, a.Phone, a.Line, a.Village, a.Commune, a.District, a.Province, a.Country, a.PostalCode, a.Map, isDefault, time.Now().UnixMilli())
		return err
	})
	return a, err
}

// Delete [Public]: deletes an address, then the newest other one can become the default.
func (m *Module) Delete(ctx context.Context, userID, id string) error {
	m.saving.Lock()
	defer m.saving.Unlock()
	return m.tx(ctx, func(tx *sql.Tx) error {
		n, err := m.exec(ctx, tx, "DELETE FROM {t} WHERE user_id = ? AND id = ?", userID, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		all, err := m.list(ctx, tx, userID)
		if err != nil || len(all) == 0 || all[0].Default {
			return err
		}
		_, err = m.exec(ctx, tx, "UPDATE {t} SET is_default = 1 WHERE user_id = ? AND id = ?", userID, all[0].ID)
		return err
	})
}

// DeleteUser [Public]: deletes all addresses of a user, for authapi.Config{OnDelete}.
func (m *Module) DeleteUser(ctx context.Context, userID string) error {
	_, err := m.exec(ctx, m.config.DB, "DELETE FROM {t} WHERE user_id = ?", userID)
	return err
}

// check [Private]: cleans and checks the texts.
func (m *Module) check(a *Address) error {
	if a.UserID == "" {
		return errors.New("address-api: UserID is required")
	}
	for _, text := range []*string{&a.Label, &a.Name, &a.Phone, &a.Line, &a.Village, &a.Commune, &a.District, &a.Province, &a.Country, &a.PostalCode} {
		*text = strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(*text, ""), "\x00", ""))
		if len([]rune(*text)) > 200 {
			return &Error{http.StatusBadRequest, "200 characters at most"}
		}
	}
	if a.Name == "" || a.Phone == "" || a.Line == "" {
		return &Error{http.StatusBadRequest, "name, phone and line are required"}
	}
	if !mapPoint.MatchString(a.Map) {
		return &Error{http.StatusBadRequest, "map must be like 11.55640,104.92820"}
	}
	if a.Country == "" {
		a.Country = m.config.Country
	}
	if m.config.Check != nil {
		if err := m.config.Check(a); err != nil {
			return &Error{http.StatusBadRequest, err.Error()}
		}
	}
	return nil
}

// database [Private]: the database or a transaction.
type database interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// tx [Private]: runs fn in a transaction.
func (m *Module) tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := m.config.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// list [Private]: reads the addresses of a user.
func (m *Module) list(ctx context.Context, db database, userID string) ([]Address, error) {
	rows, err := db.QueryContext(ctx, m.sql("SELECT id, label, name, phone, line, village, commune, district, province, country, postal_code, map_point, is_default FROM {t} WHERE user_id = ? ORDER BY is_default DESC, created_at DESC, id"), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Address{}
	for rows.Next() {
		a := Address{UserID: userID}
		var isDefault int
		if err := rows.Scan(&a.ID, &a.Label, &a.Name, &a.Phone, &a.Line, &a.Village, &a.Commune, &a.District, &a.Province, &a.Country, &a.PostalCode, &a.Map, &isDefault); err != nil {
			return nil, err
		}
		a.Default = isDefault == 1
		all = append(all, a)
	}
	return all, rows.Err()
}

// exec [Private]: runs a statement and returns the number of changed rows.
func (m *Module) exec(ctx context.Context, db database, query string, args ...any) (int64, error) {
	result, err := db.ExecContext(ctx, m.sql(query), args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// sql [Private]: sets the table name and the placeholders of the database.
func (m *Module) sql(query string) string {
	query = strings.ReplaceAll(query, "{t}", m.config.Table)
	if m.config.Dialect != "postgres" {
		return query
	}
	for n := 1; strings.Contains(query, "?"); n++ {
		query = strings.Replace(query, "?", "$"+strconv.Itoa(n), 1)
	}
	return query
}

// answer [Private]: writes the value, or the error.
func (m *Module) answer(c *gin.Context, value any, err error) {
	var refused *Error
	switch {
	case errors.As(err, &refused):
		c.JSON(refused.Status, gin.H{"error": refused.Message})
	case err != nil:
		m.config.Logger.Error("address-api: "+c.Request.Method, "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "something went wrong, try again"})
	case value == nil:
		c.Status(http.StatusNoContent)
	default:
		c.JSON(http.StatusOK, value)
	}
}

// user [Private]: returns the ID of the signed-in user, or answers 401.
func (m *Module) user(c *gin.Context) (string, bool) {
	user, ok := m.config.Auth.CurrentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"authenticated": false})
	}
	return user.ID, ok
}

// handleList [Route]: GET /api/addresses
func (m *Module) handleList(c *gin.Context) {
	if user, ok := m.user(c); ok {
		all, err := m.List(c.Request.Context(), user)
		m.answer(c, all, err)
	}
}

// handleSave [Route]: POST /api/addresses  PUT /api/addresses/:id
func (m *Module) handleSave(c *gin.Context) {
	user, ok := m.user(c)
	if !ok {
		return
	}
	var a Address
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(&a); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body"})
		return
	}
	a.UserID, a.ID = user, c.Param("id")
	a, err := m.Save(c.Request.Context(), a)
	m.answer(c, a, err)
}

// handleDelete [Route]: DELETE /api/addresses/:id
func (m *Module) handleDelete(c *gin.Context) {
	if user, ok := m.user(c); ok {
		m.answer(c, nil, m.Delete(c.Request.Context(), user, c.Param("id")))
	}
}
