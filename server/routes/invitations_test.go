// Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
package routes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"schej.it/server/db"
	"schej.it/server/logger"
	"schej.it/server/models"
	"schej.it/server/services/invitations"
)

func TestInvitationRoutes(t *testing.T) {
	uri := os.Getenv("MEET_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set MEET_TEST_MONGO_URI to an isolated MongoDB")
	}
	gin.SetMode(gin.TestMode)
	logger.Init(io.Discard)
	t.Setenv("MONGO_URI", uri)
	t.Setenv("MONGO_DB", "meet_invitation_test_"+primitive.NewObjectID().Hex())
	t.Setenv("SMTP_HOST", "not-a-real-smtp.invalid")
	t.Setenv("SMTP_USER", "test")
	t.Setenv("SMTP_PASS", "test")
	closeDB := db.Init()
	t.Cleanup(func() { db.Db.Drop(context.Background()); closeDB() })
	ctx := context.Background()
	router := func(admin bool) *gin.Engine {
		r := gin.New()
		r.Use(sessions.Sessions("test", cookie.NewStore([]byte("isolated-invitation-test-secret"))))
		InitEvents(r.Group("/api"), admin)
		return r
	}
	public, admin := router(false), router(true)
	request := func(r *gin.Engine, method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := guestRequest(r, method, path, body)
		if w.Code != status {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body.String(), status)
		}
		return w
	}
	created := request(admin, "POST", "/api/events", bson.M{"name": "<Test> poll", "duration": 4, "dates": []string{"2026-12-03T12:00:00Z"}, "type": "specific_dates", "invites": []bson.M{{"email": "ALICE@example.com", "greetingName": "<Alice>", "message": "<script>alert(1)</script>"}, {"email": "alice@example.com"}}}, 201)
	var poll struct {
		EventId string `json:"eventId"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &poll); err != nil {
		t.Fatal(err)
	}
	path := "/api/events/" + poll.EventId
	for _, route := range []struct{ method, suffix string }{{"GET", "/invites"}, {"POST", "/invites"}, {"POST", "/reminders"}} {
		request(public, route.method, path+route.suffix, bson.M{}, 404)
	}
	var list struct {
		Invitations    []models.Invitation `json:"invitations"`
		MailConfigured bool                `json:"mailConfigured"`
	}
	w := request(admin, "GET", path+"/invites", nil, 200)
	if strings.Contains(w.Body.String(), `"token"`) {
		t.Fatal("private invite token leaked")
	}
	json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Invitations) != 1 || list.Invitations[0].Status != "pending" || !list.MailConfigured {
		t.Fatalf("initial invitations: %s", w.Body.String())
	}
	request(admin, "POST", path+"/invites", bson.M{"invites": []bson.M{{"email": "bad\r\nBcc: victim@example.com"}}}, 400)
	w = request(admin, "POST", path+"/invites", bson.M{"invites": []bson.M{{"email": "Alice@example.com"}, {"email": "bob@example.com"}}}, 202)
	if !strings.Contains(w.Body.String(), `"queued":1`) {
		t.Fatalf("duplicates were not skipped: %s", w.Body.String())
	}
	var sent atomic.Int32
	deliver := func(_, to, subject, body string) error {
		sent.Add(1)
		if !strings.Contains(body, "?invite=") {
			t.Error("missing personal invitation link")
		}
		if strings.Contains(body, "<script>") || strings.Contains(body, "<Alice>") {
			t.Error("unescaped user content")
		}
		return nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := invitations.DispatchOne(ctx, deliver); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if sent.Load() != 2 {
		t.Fatalf("sent %d emails for two invitees", sent.Load())
	}
	w = request(admin, "POST", path+"/reminders", bson.M{}, 202)
	if !strings.Contains(w.Body.String(), `"queued":0`) {
		t.Fatal("cooldown did not prevent a duplicate send")
	}
	// A slow/backlogged initial delivery gets a full cooldown after acceptance.
	db.InvitationsCollection.UpdateMany(ctx, bson.M{}, bson.M{"$set": bson.M{"queuedAt": time.Now().Add(-2 * time.Minute)}})
	w = request(admin, "POST", path+"/reminders", bson.M{}, 202)
	if !strings.Contains(w.Body.String(), `"queued":0`) {
		t.Fatal("recently sent email was repeated after an old queue timestamp")
	}
	var alice models.Invitation
	if err := db.InvitationsCollection.FindOne(ctx, bson.M{"email": "alice@example.com"}).Decode(&alice); err != nil {
		t.Fatal(err)
	}
	request(public, "GET", path+"/invitation?token=invalid", nil, 404)
	w = request(public, "GET", path+"/invitation?token="+alice.Token, nil, 200)
	if !strings.Contains(w.Body.String(), "alice@example.com") || strings.Contains(w.Body.String(), "bob@example.com") {
		t.Fatal("invitation lookup exposed another recipient")
	}
	request(public, "POST", path+"/response", bson.M{"guest": true, "name": "Alice", "password": "secret", "email": "wrong@example.com", "inviteToken": alice.Token, "availability": []string{"2026-12-03T12:00:00Z"}}, 200)
	db.InvitationsCollection.UpdateMany(ctx, bson.M{}, bson.M{"$set": bson.M{"queuedAt": time.Now().Add(-2 * time.Minute), "lastSentAt": time.Now().Add(-2 * time.Minute)}})
	w = request(admin, "POST", path+"/reminders", bson.M{"message": "Please fill this in."}, 202)
	if !strings.Contains(w.Body.String(), `"queued":1`) {
		t.Fatalf("responded recipient was not skipped: %s", w.Body.String())
	}
	_, err := invitations.DispatchOne(ctx, func(_, to, subject, body string) error {
		if to != "bob@example.com" || !strings.Contains(subject, "Reminder:") || !strings.Contains(body, "Please fill this in.") {
			t.Error("wrong follow-up recipient/content")
		}
		return errors.New("simulated SMTP failure")
	})
	if err != nil {
		t.Fatal(err)
	}
	w = request(admin, "GET", path+"/invites", nil, 200)
	json.Unmarshal(w.Body.Bytes(), &list)
	if !list.Invitations[0].Responded || list.Invitations[1].Status != "failed" || list.Invitations[1].Error == "" {
		t.Fatalf("response/failure state: %s", w.Body.String())
	}
	db.InvitationsCollection.UpdateMany(ctx, bson.M{}, bson.M{"$set": bson.M{"queuedAt": time.Now().Add(-2 * time.Minute), "lastSentAt": time.Now().Add(-2 * time.Minute)}})
	request(admin, "POST", path+"/reminders", bson.M{"emails": []string{"bob@example.com"}}, 202)
	if worked, err := invitations.DispatchOne(ctx, deliver); !worked || err != nil {
		t.Fatalf("retry: %v %v", worked, err)
	}
	if sent.Load() != 3 {
		t.Fatal("retry did not send exactly once")
	}
	// Poll metadata writes cannot overwrite invitation status in its collection.
	db.EventsCollection.UpdateByID(ctx, utilsObjectID(poll.EventId), bson.M{"$set": bson.M{"name": "Updated poll", "remindees": []models.Remindee{}}})
	w = request(admin, "GET", path+"/invites", nil, 200)
	json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Invitations) != 2 || !list.Invitations[0].Responded {
		t.Fatal("metadata update lost invitation status")
	}
	// Restart recovery fails an uncertain delivery rather than sending twice.
	db.InvitationsCollection.UpdateOne(ctx, bson.M{"email": "bob@example.com"}, bson.M{"$set": bson.M{"status": "sending", "leaseUntil": time.Now().Add(-time.Minute)}})
	if worked, err := invitations.DispatchOne(ctx, deliver); worked || err != nil {
		t.Fatalf("uncertain delivery retried: %v %v", worked, err)
	}
	t.Setenv("SMTP_HOST", "")
	request(admin, "POST", path+"/invites", bson.M{"invites": []bson.M{{"email": "carol@example.com"}}}, 503)
	request(admin, "POST", path+"/reminders", bson.M{}, 503)
	t.Setenv("SMTP_HOST", "not-a-real-smtp.invalid")
	db.EventsCollection.UpdateByID(ctx, utilsObjectID(poll.EventId), bson.M{"$set": bson.M{"isArchived": true}})
	request(admin, "POST", path+"/invites", bson.M{"invites": []bson.M{{"email": "carol@example.com"}}}, 409)
	request(admin, "POST", path+"/reminders", bson.M{}, 409)
}

func utilsObjectID(id string) primitive.ObjectID {
	parsed, _ := primitive.ObjectIDFromHex(id)
	return parsed
}
