// Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
package routes

import (
	"context"
	"encoding/json"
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
	"schej.it/server/services/invitations"
)

func TestWaitingForRoutes(t *testing.T) {
	uri := os.Getenv("MEET_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set MEET_TEST_MONGO_URI to an isolated MongoDB")
	}
	gin.SetMode(gin.TestMode)
	logger.Init(io.Discard)
	t.Setenv("MONGO_URI", uri)
	t.Setenv("MONGO_DB", "meet_waiting_test_"+primitive.NewObjectID().Hex())
	t.Setenv("SMTP_HOST", "not-a-real-smtp.invalid")
	t.Setenv("SMTP_USER", "test")
	t.Setenv("SMTP_PASS", "test")
	closeDB := db.Init()
	t.Cleanup(func() { db.Db.Drop(context.Background()); closeDB() })
	router := func(admin bool) *gin.Engine {
		r := gin.New()
		r.Use(sessions.Sessions("test", cookie.NewStore([]byte("isolated-waiting-test-secret"))))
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
	created := request(admin, "POST", "/api/events", bson.M{"name": "Waiting test", "duration": 4, "dates": []string{"2026-12-03T12:00:00Z"}, "type": "specific_dates", "invites": []bson.M{{"email": "alice@example.com", "greetingName": "Alice"}, {"email": "bob@example.com"}, {"email": "remove@example.com", "greetingName": "Remove me"}}}, 201)
	var poll struct {
		EventId string `json:"eventId"`
	}
	json.Unmarshal([]byte(created), &poll)
	path := "/api/events/" + poll.EventId
	ctx := context.Background()
	find := func(email string) models.Invitation {
		t.Helper()
		var inv models.Invitation
		if err := db.InvitationsCollection.FindOne(ctx, bson.M{"email": email}).Decode(&inv); err != nil {
			t.Fatal(err)
		}
		return inv
	}
	alice, bob, removed := find("alice@example.com"), find("bob@example.com"), find("remove@example.com")
	hidden := request(public, "GET", path+"/waiting-for", nil, 200)
	if !strings.Contains(hidden, `"invitations":[]`) || strings.Contains(hidden, "Alice") {
		t.Fatal("private waiting list leaked")
	}
	request(public, "POST", path+"/response", bson.M{"guest": true, "name": "Alice", "waitingForId": alice.Id.Hex()}, 400)
	for _, action := range []struct{ method, suffix string }{{"PUT", "/waiting-for"}, {"PATCH", "/invites/" + alice.Id.Hex()}, {"DELETE", "/invites/" + alice.Id.Hex()}} {
		request(public, action.method, path+action.suffix, bson.M{"showToGuests": true, "greetingName": "Attack"}, 404)
	}
	request(admin, "PUT", path+"/waiting-for", bson.M{"showToGuests": true}, 200)
	request(admin, "PATCH", path+"/invites/"+alice.Id.Hex(), bson.M{"greetingName": "Alice Smith"}, 200)
	visible := request(public, "GET", path+"/waiting-for", nil, 200)
	for _, secret := range []string{"@", "email", "token", "pendingMessage", "lastSentAt", alice.Token} {
		if strings.Contains(visible, secret) {
			t.Fatalf("guest projection leaked %s: %s", secret, visible)
		}
	}
	if !strings.Contains(visible, "Alice Smith") || !strings.Contains(visible, "Invited guest") {
		t.Fatal("missing public display names")
	}
	request(public, "POST", path+"/response", bson.M{"guest": true, "name": "A different display name", "password": "edit-secret", "waitingForId": alice.Id.Hex(), "email": bob.Email, "availability": []string{}}, 200)
	if !find(alice.Email).Responded {
		t.Fatal("generic selection did not mark responded")
	}
	var stored models.EventResponse
	if err := db.EventResponsesCollection.FindOne(ctx, bson.M{"eventId": utilsObjectID(poll.EventId), "userId": "A different display name"}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.Response.InvitationId != alice.Id || stored.Response.Email != bob.Email {
		t.Fatal("selection failed to persist or copied private invitation email")
	}
	request(public, "GET", path+"/waiting-for", nil, 200)
	if find(bob.Email).Responded {
		t.Fatal("a selected invitee also claimed a different contact email")
	}
	request(public, "POST", path+"/response", bson.M{"guest": true, "name": "A different display name", "password": "wrong", "waitingForId": bob.Id.Hex()}, 403)
	if find(bob.Email).Responded {
		t.Fatal("failed password check claimed another invitee")
	}
	request(public, "POST", path+"/response", bson.M{"guest": true, "name": "A different display name", "password": "edit-secret", "email": bob.Email}, 200)
	if find(bob.Email).Responded {
		t.Fatal("editing an associated response claimed its contact email")
	}
	request(public, "POST", path+"/response", bson.M{"guest": true, "name": "Bob", "inviteToken": bob.Token, "email": "wrong@example.com"}, 200)
	if !find(bob.Email).Responded {
		t.Fatal("email link did not mark responded")
	}
	if strings.Contains(request(public, "GET", path, nil, 200), "@") {
		t.Fatal("public event exposed invitation or response emails")
	}
	if strings.Contains(request(public, "GET", path+"/responses?timeMin=2026-12-01T00:00:00Z&timeMax=2026-12-10T00:00:00Z", nil, 200), "@") {
		t.Fatal("public response endpoint exposed emails")
	}
	request(public, "POST", path+"/response", bson.M{"guest": true, "name": "A different display name", "password": "edit-secret"}, 200)
	if err := db.EventResponsesCollection.FindOne(ctx, bson.M{"eventId": utilsObjectID(poll.EventId), "userId": "A different display name"}).Decode(&stored); err != nil || stored.Response.InvitationId != alice.Id {
		t.Fatal("edit lost the invitation association")
	}
	// Removing a queued invite cancels it, keeps responses, and invalidates its link.
	t.Setenv("SMTP_HOST", "")
	request(admin, "DELETE", path+"/invites/"+removed.Id.Hex(), nil, 200)
	request(admin, "PATCH", path+"/invites/"+alice.Id.Hex(), bson.M{"greetingName": "Updated name"}, 200)
	stale := db.GetEventById(poll.EventId)
	request(admin, "PUT", path+"/waiting-for", bson.M{"showToGuests": false}, 200)
	db.EventsCollection.UpdateByID(ctx, stale.Id, bson.M{"$set": eventWithoutWaitingVisibility(stale)})
	if !strings.Contains(request(public, "GET", path+"/waiting-for", nil, 200), `"showWaitingFor":false`) {
		t.Fatal("stale event snapshot undid a privacy change")
	}
	request(public, "GET", path+"/invitation?token="+removed.Token, nil, 404)
	if strings.Contains(request(admin, "GET", path+"/invites", nil, 200), removed.Email) {
		t.Fatal("removed invite still listed")
	}
	event := db.GetEventById(poll.EventId)
	legacy := []models.Remindee{{Email: removed.Email}}
	event.Remindees = &legacy
	db.EventsCollection.UpdateByID(ctx, event.Id, bson.M{"$set": bson.M{"remindees": legacy}})
	if strings.Contains(request(public, "GET", path, nil, 200), removed.Email) {
		t.Fatal("public event exposed legacy invite emails")
	}
	list, err := invitations.List(ctx, event)
	if err != nil || len(list) != 2 {
		t.Fatalf("legacy import resurrected removed invite: %v %v", len(list), err)
	}
	sent := 0
	worked, err := invitations.DispatchOne(ctx, func(_, _, _, _ string) error { sent++; return nil })
	if worked || err != nil || sent != 0 {
		t.Fatal("removed or responded invite was delivered")
	}
	if len(db.GetEventResponses(poll.EventId)) != 2 {
		t.Fatal("removal deleted availability")
	}
	// The operator can explicitly re-add a removed person, with a fresh token.
	t.Setenv("SMTP_HOST", "not-a-real-smtp.invalid")
	request(admin, "POST", path+"/invites", bson.M{"invites": []bson.M{{"email": removed.Email, "greetingName": "Re-added"}}}, 202)
	restored := find(removed.Email)
	if restored.Removed || restored.Token == removed.Token || restored.GreetingName != "Re-added" {
		t.Fatal("re-add did not restore a new invitation")
	}
	worked, err = invitations.DispatchOne(ctx, func(_, to, _, _ string) error {
		if to != removed.Email {
			t.Error("wrong recipient")
		}
		sent++
		return nil
	})
	if !worked || err != nil || sent != 1 {
		t.Fatal("restored invite did not send once")
	}
	if !strings.Contains(request(public, "GET", path+"/waiting-for", nil, 200), `"invitations":[]`) {
		t.Fatal("disabling visibility did not hide names")
	}
	request(public, "POST", path+"/response", bson.M{"guest": true, "name": "Generic email guest", "email": restored.Email}, 200)
	if !find(restored.Email).Responded {
		t.Fatal("generic invited email did not match the private list")
	}

	// Selection and management IDs are scoped to their own poll.
	otherJSON := request(admin, "POST", "/api/events", bson.M{"name": "Other poll", "duration": 4, "dates": []string{"2026-12-03T12:00:00Z"}, "type": "specific_dates", "showWaitingFor": true, "invites": []bson.M{{"email": "other@example.com", "greetingName": "Other"}}}, 201)
	var other struct {
		EventId string `json:"eventId"`
	}
	json.Unmarshal([]byte(otherJSON), &other)
	otherInvite := find("other@example.com")
	request(admin, "PUT", path+"/waiting-for", bson.M{"showToGuests": true}, 200)
	request(public, "POST", path+"/response", bson.M{"guest": true, "name": "Wrong poll", "waitingForId": otherInvite.Id.Hex()}, 400)
	otherPath := "/api/events/" + other.EventId
	if !strings.Contains(request(public, "GET", otherPath+"/waiting-for", nil, 200), "Other") {
		t.Fatal("creation visibility option was not saved")
	}
	request(admin, "PATCH", path+"/invites/"+otherInvite.Id.Hex(), bson.M{"greetingName": "Attack"}, 404)
	request(admin, "DELETE", path+"/invites/"+otherInvite.Id.Hex(), nil, 404)

	// The same association works for a sign-up slot, not only a time grid.
	blockId := primitive.NewObjectID()
	signupJSON := request(admin, "POST", "/api/events", bson.M{"name": "Sign up", "duration": 4, "dates": []string{"2026-12-03T12:00:00Z"}, "type": "specific_dates", "isSignUpForm": true, "showWaitingFor": true, "signUpBlocks": []bson.M{{"_id": blockId.Hex(), "name": "Slot", "capacity": 3, "startDate": "2026-12-03T12:00:00Z", "endDate": "2026-12-03T13:00:00Z"}}, "invites": []bson.M{{"email": "sam@example.com", "greetingName": "Sam"}}}, 201)
	var signup struct {
		EventId string `json:"eventId"`
	}
	json.Unmarshal([]byte(signupJSON), &signup)
	sam := find("sam@example.com")
	request(public, "POST", "/api/events/"+signup.EventId+"/response", bson.M{"guest": true, "name": "Sign up person", "waitingForId": sam.Id.Hex(), "signUpBlockIds": []string{blockId.Hex()}}, 200)
	if !find(sam.Email).Responded || db.GetEventById(signup.EventId).SignUpResponses["Sign up person"].InvitationId != sam.Id {
		t.Fatal("sign-up response lost the invitation association")
	}
}
