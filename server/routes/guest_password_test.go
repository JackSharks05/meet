// Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/crypto/bcrypt"
	"schej.it/server/db"
	"schej.it/server/logger"
	"schej.it/server/models"
)

func guestRequest(router *gin.Engine, method, path string, body any) *httptest.ResponseRecorder {
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestGuestPasswordChecks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	hash, _ := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	for _, test := range []struct {
		name, hash, password string
		admin, allowed       bool
	}{
		{"correct", string(hash), "secret", false, true},
		{"missing", string(hash), "", false, false},
		{"wrong", string(hash), "wrong", false, false},
		{"overlong", string(hash), strings.Repeat("a", 73), false, false},
		{"no password is admin-only", "", "", false, false},
		{"cannot claim unprotected", "", "new password", false, false},
		{"admin bypass", string(hash), "", true, true},
		{"admin legacy", "", "", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if got := checkGuestPassword(c, test.hash, test.password, test.admin); got != test.allowed {
				t.Fatalf("allowed = %v", got)
			}
		})
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	if _, ok := newGuestPassword(c, strings.Repeat("a", 73)); ok {
		t.Fatal("accepted overlong password")
	}
}

func TestGuestPasswordRateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	hash, _ := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	for i := 0; i < 31; i++ {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/", nil)
		c.Params = gin.Params{{Key: "eventId", Value: "rate-limit-test"}}
		if checkGuestPassword(c, string(hash), "wrong", false) {
			t.Fatal("wrong password accepted")
		}
		if i == 30 && w.Code != 429 {
			t.Fatalf("got %d instead of rate limit", w.Code)
		}
		if !checkGuestPassword(c, string(hash), "", true) {
			t.Fatal("admin was rate limited")
		}
	}
}

// Run against an isolated MongoDB container; never uses the deployment's URI.
func TestGuestPasswordRoutes(t *testing.T) {
	uri := os.Getenv("MEET_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set MEET_TEST_MONGO_URI to an isolated MongoDB container")
	}
	gin.SetMode(gin.TestMode)
	logger.Init(io.Discard)
	t.Setenv("MONGO_URI", uri)
	t.Setenv("MONGO_DB", "meet_guest_password_test_"+primitive.NewObjectID().Hex())
	closeDB := db.Init()
	t.Cleanup(func() { db.Db.Drop(context.Background()); closeDB() })
	newRouter := func(admin bool) *gin.Engine {
		r := gin.New()
		r.Use(sessions.Sessions("test-session", cookie.NewStore([]byte("isolated-test-session-secret"))))
		InitEvents(r.Group("/api"), admin)
		return r
	}
	public, admin := newRouter(false), newRouter(true)
	newPoll := func(signup bool) string {
		count := 0
		event := models.Event{Id: primitive.NewObjectID(), Name: "Password test", Type: models.SPECIFIC_DATES, NumResponses: &count, IsSignUpForm: &signup}
		if _, err := db.EventsCollection.InsertOne(context.Background(), event); err != nil {
			t.Fatal(err)
		}
		return "/api/events/" + event.Id.Hex()
	}
	check := func(router *gin.Engine, method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := guestRequest(router, method, path, body)
		if w.Code != status {
			t.Fatalf("%s %s: got %d: %s, want %d", method, path, w.Code, w.Body.String(), status)
		}
		return w
	}
	for _, signup := range []bool{false, true} {
		label := "availability"
		if signup {
			label = "sign-up"
		}
		t.Run(label, func(t *testing.T) {
			path := newPoll(signup)
			payload := bson.M{"guest": true, "name": "Alice", "password": "original-secret", "availability": []string{"2026-11-27T12:00:00Z"}}
			check(public, "POST", path+"/response", payload, 200)
			payload["password"] = "wrong"
			check(public, "POST", path+"/response", payload, 403)
			delete(payload, "password")
			payload["admin"] = true
			check(public, "POST", path+"/response", payload, 403)
			delete(payload, "admin")
			check(public, "POST", path+"/verify-guest", bson.M{"name": "Alice", "password": "wrong"}, 403)
			check(public, "POST", path+"/verify-guest", bson.M{"name": "Alice", "password": "original-secret"}, 204)
			payload["password"] = "original-secret"
			check(public, "POST", path+"/response", payload, 200)
			payload["password"] = "admin-must-not-replace-password"
			check(admin, "POST", path+"/response", payload, 200)
			check(public, "POST", path+"/verify-guest", bson.M{"name": "Alice", "password": "original-secret"}, 204)
			w := check(public, "GET", path, nil, 200)
			if strings.Contains(w.Body.String(), "passwordHash") || strings.Contains(w.Body.String(), "original-secret") || strings.Contains(w.Body.String(), "$2a$") {
				t.Fatal("credential leaked in event JSON")
			}
			if !strings.Contains(w.Body.String(), `"passwordProtected":true`) {
				t.Fatal("missing password protection status")
			}
			if !signup {
				w = check(public, "GET", path+"/responses?timeMin=2026-11-27T00:00:00Z&timeMax=2026-11-28T00:00:00Z", nil, 200)
				if strings.Contains(w.Body.String(), "passwordHash") || strings.Contains(w.Body.String(), "$2a$") {
					t.Fatal("credential leaked in response JSON")
				}
			}
			check(public, "DELETE", path+"/response", bson.M{"guest": true, "name": "Alice"}, 403)
			check(public, "POST", path+"/rename-user", bson.M{"oldName": "Alice", "newName": "Alicia"}, 403)
			check(public, "POST", path+"/rename-user", bson.M{"oldName": "Alice", "newName": "Alicia", "password": "original-secret"}, 200)
			check(public, "POST", path+"/verify-guest", bson.M{"name": "Alicia", "password": "original-secret"}, 204)
			check(public, "DELETE", path+"/response", bson.M{"guest": true, "name": "Alicia", "password": "original-secret"}, 200)
			payload = bson.M{"guest": true, "name": "Bob"}
			check(public, "POST", path+"/response", payload, 200)
			payload["password"] = "cannot-claim"
			check(public, "POST", path+"/response", payload, 403)
			check(admin, "POST", path+"/response", payload, 200)
			check(public, "POST", path+"/verify-guest", bson.M{"name": "Bob", "password": "cannot-claim"}, 403)
			check(admin, "POST", path+"/rename-user", bson.M{"oldName": "Bob", "newName": "Robert"}, 200)
			check(admin, "DELETE", path+"/response", bson.M{"guest": true, "name": "Robert"}, 200)
			check(public, "POST", path+"/response", bson.M{"guest": true, "name": "Carol", "password": "protected"}, 200)
			check(admin, "DELETE", path+"/response", bson.M{"guest": true, "name": "Carol"}, 200)
		})
	}
	t.Run("concurrent first submissions cannot take over a name", func(t *testing.T) {
		path := newPoll(false)
		var wg sync.WaitGroup
		results := make(chan int, 2)
		for _, password := range []string{"one", "two"} {
			wg.Add(1)
			go func(password string) {
				defer wg.Done()
				results <- guestRequest(public, "POST", path+"/response", bson.M{"guest": true, "name": "Race", "password": password}).Code
			}(password)
		}
		wg.Wait()
		close(results)
		successes := 0
		for status := range results {
			if status == 200 {
				successes++
			} else if status != 403 && status != 409 {
				t.Fatalf("unexpected status %d", status)
			}
		}
		if successes != 1 {
			t.Fatalf("%d concurrent submissions succeeded", successes)
		}
	})
}
