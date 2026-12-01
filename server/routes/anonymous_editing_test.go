// Added by Jack de Haan, 2026-12-01 (meet fork of Timeful). See NOTICE.
package routes

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"schej.it/server/db"
	"schej.it/server/logger"
	"schej.it/server/models"
	"schej.it/server/utils"
)

func TestAnonymousEditingRoutes(t *testing.T) {
	uri := os.Getenv("MEET_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set MEET_TEST_MONGO_URI to an isolated MongoDB")
	}
	gin.SetMode(gin.TestMode)
	logger.Init(io.Discard)
	t.Setenv("MONGO_URI", uri)
	t.Setenv("MONGO_DB", "meet_anonymous_test_"+primitive.NewObjectID().Hex())
	closeDB := db.Init()
	t.Cleanup(func() { db.Db.Drop(context.Background()); closeDB() })
	router := func(admin bool) *gin.Engine {
		r := gin.New()
		r.Use(sessions.Sessions("test", cookie.NewStore([]byte("isolated-anonymous-test-secret"))))
		InitEvents(r.Group("/api"), admin)
		return r
	}
	public, admin := router(false), router(true)
	request := func(r *gin.Engine, method, path string, body any, status int) string {
		t.Helper()
		w := guestRequest(r, method, path, body)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body.String(), status)
		}
		return w.Body.String()
	}
	ctx := context.Background()
	for _, signup := range []bool{false, true} {
		label := "availability"
		if signup {
			label = "signup"
		}
		t.Run(label, func(t *testing.T) {
			count := 0
			slug := "anonymous-" + label
			event := models.Event{Id: primitive.NewObjectID(), ShortId: &slug, Name: "Existing published poll", Type: models.SPECIFIC_DATES, NumResponses: &count, IsSignUpForm: &signup}
			if _, err := db.EventsCollection.InsertOne(ctx, event); err != nil {
				t.Fatal(err)
			}
			path := "/api/events/" + slug
			request(public, "POST", path+"/response", bson.M{"guest": true, "name": "Alice", "email": "alice@example.com", "password": "original-secret"}, 200)
			request(public, "POST", path+"/response", bson.M{"guest": true, "name": "Legacy"}, 200)
			originalHash, _ := guestResponseHash(db.GetEventById(event.Id.Hex()), "Alice")
			edit := bson.M{"guest": true, "name": "Alice", "availability": []string{"2026-12-03T12:00:00Z"}, "password": "wrong", "allowAnonymousEditing": true}
			request(public, "POST", path+"/response", edit, 403)
			request(public, "POST", path+"/response", bson.M{"guest": true, "responseId": "Alice"}, 403)
			request(public, "PUT", path+"/anonymous-editing", bson.M{"enabled": true}, 404)
			request(admin, "PUT", path+"/anonymous-editing", bson.M{}, 400)
			// Keep a stale snapshot to model an in-flight response/event save.
			stale := db.GetEventById(event.Id.Hex())
			request(admin, "PUT", path+"/anonymous-editing", bson.M{"enabled": true}, 200)
			if _, err := db.EventsCollection.UpdateByID(ctx, event.Id, bson.M{"$set": eventWithoutWaitingVisibility(stale)}); err != nil {
				t.Fatal(err)
			}
			if !utils.Coalesce(db.GetEventById(event.Id.Hex()).AllowAnonymousEditing) {
				t.Fatal("stale save reset access setting")
			}
			for _, endpoint := range []string{"", "/waiting-for", "/invites"} {
				r := public
				if endpoint == "/invites" {
					r = admin
				}
				if !strings.Contains(request(r, "GET", path+endpoint, nil, 200), `"allowAnonymousEditing":true`) {
					t.Fatal("access mode not exposed")
				}
			}
			request(public, "POST", path+"/response", edit, 200)
			request(public, "POST", path+"/verify-guest", bson.M{"name": "Alice"}, 204)
			request(public, "POST", path+"/response", bson.M{"guest": true, "name": "Legacy"}, 200)
			block := primitive.NewObjectID()
			request(public, "POST", path+"/response", bson.M{"guest": true, "responseId": "Alice", "email": "attacker@example.com", "password": "replacement", "signUpBlockIds": []primitive.ObjectID{block}, "availability": []string{"2026-12-03T13:00:00Z"}}, 200)
			reloaded := db.GetEventById(event.Id.Hex())
			hash, _ := guestResponseHash(reloaded, "Alice")
			if hash != originalHash {
				t.Fatal("anonymous edit replaced password")
			}
			if signup {
				r := reloaded.SignUpResponses["Alice"]
				if r.Email != "alice@example.com" || len(r.SignUpBlockIds) != 1 || r.SignUpBlockIds[0] != block {
					t.Fatal("signup availability or metadata changed incorrectly")
				}
			} else {
				_, r := findResponse(db.GetEventResponses(event.Id.Hex()), "Alice")
				if r.Email != "alice@example.com" || len(r.Availability) != 1 {
					t.Fatal("availability or metadata changed incorrectly")
				}
				// Account responses also permit availability edits, without changing identity.
				account := primitive.NewObjectID()
				_, err := db.EventResponsesCollection.InsertOne(ctx, models.EventResponse{Id: primitive.NewObjectID(), EventId: event.Id, UserId: account.Hex(), Response: &models.Response{UserId: account, Email: "account@example.com"}})
				if err != nil {
					t.Fatal(err)
				}
				request(public, "POST", path+"/response", bson.M{"guest": true, "responseId": account.Hex(), "name": "Imposter", "availability": []string{"2026-12-03T14:00:00Z"}}, 200)
				_, r = findResponse(db.GetEventResponses(event.Id.Hex()), account.Hex())
				if r.UserId != account || r.Name != "" || r.Email != "account@example.com" || len(r.Availability) != 1 {
					t.Fatal("account edit changed identity or failed")
				}
			}
			request(public, "POST", path+"/response", bson.M{"guest": true, "responseId": "Missing"}, 404)
			// The option permits editing availability, not deleting/renaming people.
			request(public, "DELETE", path+"/response", bson.M{"guest": true, "name": "Alice"}, 403)
			request(public, "POST", path+"/rename-user", bson.M{"oldName": "Alice", "newName": "Mallory"}, 403)
			request(admin, "PUT", path+"/anonymous-editing", bson.M{"enabled": false}, 200)
			request(public, "POST", path+"/response", edit, 403)
			request(public, "POST", path+"/response", bson.M{"guest": true, "responseId": "Alice"}, 403)
			request(public, "POST", path+"/response", bson.M{"guest": true, "name": "Legacy"}, 403)
			edit["password"] = "original-secret"
			request(public, "POST", path+"/response", edit, 200)
			request(admin, "POST", path+"/response", bson.M{"guest": true, "responseId": "Alice"}, 200)
			// An enabled poll still closes when archived.
			request(admin, "PUT", path+"/anonymous-editing", bson.M{"enabled": true}, 200)
			db.EventsCollection.UpdateByID(ctx, event.Id, bson.M{"$set": bson.M{"isArchived": true}})
			request(public, "POST", path+"/response", bson.M{"guest": true, "responseId": "Alice"}, 404)
		})
	}
}
