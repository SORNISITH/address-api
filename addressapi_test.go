package addressapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	authapi "github.com/SORNISITH/auth-api"
	dbconnector "github.com/SORNISITH/db-connector"
	"github.com/gin-gonic/gin"
)

type headerAuth struct{}

func (headerAuth) CurrentUser(c *gin.Context) (authapi.User, bool) {
	id := c.GetHeader("X-User")
	return authapi.User{ID: id}, id != ""
}
func (headerAuth) InjectUser() gin.HandlerFunc { return func(*gin.Context) {} }
func (a headerAuth) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, ok := a.CurrentUser(c); !ok {
			c.AbortWithStatus(http.StatusUnauthorized)
		}
	}
}

func TestAddresses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	eachDatabase(t, func(t *testing.T, db *sql.DB, dialect, table string) {
		r := gin.New()
		// A table from before the map.
		if _, err := db.Exec("CREATE TABLE " + table + " (user_id VARCHAR(191) NOT NULL, id VARCHAR(40) NOT NULL, label VARCHAR(200) NOT NULL, name VARCHAR(200) NOT NULL, phone VARCHAR(200) NOT NULL, line VARCHAR(200) NOT NULL, village VARCHAR(200) NOT NULL, commune VARCHAR(200) NOT NULL, district VARCHAR(200) NOT NULL, province VARCHAR(200) NOT NULL, country VARCHAR(200) NOT NULL, postal_code VARCHAR(200) NOT NULL, is_default INTEGER NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (user_id, id))"); err != nil {
			t.Fatal(err)
		}
		m := New(Config{Router: r, Auth: headerAuth{}, DB: db, Dialect: dialect, Table: table, Max: 2, Check: func(a *Address) error {
			if a.Province == "Mars" {
				return errors.New("too far")
			}
			return nil
		}})
		if err := m.Init(); err != nil {
			t.Fatal(err)
		}
		do := func(user, method, path, body string, status int) (a Address, all []Address) {
			t.Helper()
			q := httptest.NewRequest(method, "/api/addresses"+path, strings.NewReader(body))
			q.Header.Set("X-User", user)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, q)
			if w.Code != status {
				t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
			}
			_ = json.Unmarshal(w.Body.Bytes(), &a)
			_ = json.Unmarshal(w.Body.Bytes(), &all)
			return a, all
		}
		const home = `{"name":"Dara","phone":"012","line":"Street 271","province":"ភ្នំពេញ","user_id":"b","id":"x"}`
		do("", "GET", "", "", 401)
		do("a", "POST", "", `{"name":"Dara"}`, 400)
		do("a", "POST", "", `{"name":"Dara","phone":"1","line":"x","province":"Mars"}`, 400)
		do("a", "POST", "", `{"name":"Dara","phone":"1","line":"x","map":"javascript:1"}`, 400)
		first, _ := do("a", "POST", "", strings.Replace(home, "{", `{"map":"11.55640,104.92820",`, 1), 200)
		if saved, err := m.List(t.Context(), "a"); err != nil || saved[0].Map != "11.55640,104.92820" {
			t.Fatal(saved, err)
		}
		if !first.Default || first.Country != "Cambodia" || first.ID == "x" {
			t.Fatalf("%+v", first)
		}
		second, _ := do("a", "POST", "", strings.Replace(home, "{", `{"default":true,`, 1), 200)
		do("a", "POST", "", home, 409)
		do("b", "PUT", "/"+first.ID, home, 404)
		do("b", "DELETE", "/"+first.ID, "", 404)
		defaults := func(want string) {
			t.Helper()
			_, all := do("a", "GET", "", "", 200)
			count := 0
			for _, a := range all {
				if a.Default {
					count++
				}
			}
			if count != 1 || all[0].ID != want || all[0].Province != "ភ្នំពេញ" {
				t.Fatalf("%+v", all)
			}
		}
		defaults(second.ID)
		do("a", "PUT", "/"+second.ID, home, 200) // default stays
		defaults(second.ID)
		do("a", "DELETE", "/"+second.ID, "", 204)
		defaults(first.ID)
		if err := m.DeleteUser(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
		if _, all := do("a", "GET", "", "", 200); len(all) != 0 {
			t.Error(all)
		}
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				_, err := m.Save(context.Background(), Address{UserID: "c", Name: "c", Phone: "1", Line: "x"})
				var refused *Error
				if err != nil && !errors.As(err, &refused) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		all, err := m.List(context.Background(), "c")
		if err != nil || len(all) != 2 || !all[0].Default || all[1].Default {
			t.Errorf("saved at the same time: %+v %v", all, err)
		}
	})
}

// eachDatabase runs a test on SQLite, and on PostgreSQL and MySQL when they answer.
func eachDatabase(t *testing.T, test func(t *testing.T, db *sql.DB, dialect, table string)) {
	for name, dsn := range map[string]string{
		"sqlite":   filepath.Join(t.TempDir(), "test.db"),
		"postgres": env("DB_TEST_POSTGRES_DSN", "postgres://nzshare:nzshare@127.0.0.1:5432/nzshare?sslmode=disable"),
		"mysql":    env("DB_TEST_MYSQL_DSN", "nzshare:nzshare@tcp(127.0.0.1:3306)/nzshare?parseTime=true"),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db, err := dbconnector.Open(ctx, dbconnector.Config{Dialect: dbconnector.Dialect(name), DSN: dsn})
			if err != nil {
				if name == "sqlite" {
					t.Fatal(err)
				}
				t.Skip("no server: ", err)
			}
			table := fmt.Sprintf("nz_test_%d", time.Now().UnixNano()%1e10)
			t.Cleanup(func() {
				if _, err := db.DB.Exec("DROP TABLE IF EXISTS " + table); err != nil {
					t.Error(err)
				}
				db.Close()
			})
			test(t, db.DB, name, table)
		})
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
