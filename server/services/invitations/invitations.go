// Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
package invitations

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"schej.it/server/db"
	"schej.it/server/logger"
	"schej.it/server/models"
	emailsvc "schej.it/server/services/email"
	"schej.it/server/utils"
)

type Input struct {
	Email        string `json:"email"`
	GreetingName string `json:"greetingName"`
	Message      string `json:"message"`
}

type Result struct {
	Queued  int `json:"queued"`
	Skipped int `json:"skipped"`
}

func Normalize(inputs []Input) ([]Input, error) {
	if len(inputs) > 100 {
		return nil, errors.New("Add at most 100 invitees at a time.")
	}
	result := make([]Input, 0, len(inputs))
	seen := make(map[string]bool)
	for _, input := range inputs {
		if strings.ContainsAny(input.Email, "\r\n") {
			return nil, errors.New("Enter a valid email address for each invitee.")
		}
		address, err := mail.ParseAddress(strings.TrimSpace(input.Email))
		if err != nil || len(address.Address) > 254 {
			return nil, errors.New("Enter a valid email address for each invitee.")
		}
		input.Email = strings.ToLower(address.Address)
		input.GreetingName = strings.TrimSpace(input.GreetingName)
		input.Message = strings.TrimSpace(input.Message)
		if len(input.GreetingName) > 200 || len(input.Message) > 5000 {
			return nil, errors.New("Invite names or messages are too long.")
		}
		if !seen[input.Email] {
			seen[input.Email] = true
			result = append(result, input)
		}
	}
	return result, nil
}

func newInvitation(eventId primitive.ObjectID, input Input) (models.Invitation, error) {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return models.Invitation{}, err
	}
	return models.Invitation{Id: primitive.NewObjectID(), EventId: eventId, Email: input.Email, GreetingName: input.GreetingName, Message: input.Message, Token: base64.RawURLEncoding.EncodeToString(token[:]), Status: "idle"}, nil
}

// Import old invitees without sending mail. Separate storage survives whole-event
// writes from older clients; existing canonical records are never overwritten.
func importLegacy(ctx context.Context, event *models.Event) error {
	if event.Remindees == nil {
		return nil
	}
	for _, old := range *event.Remindees {
		inputs, err := Normalize([]Input{{Email: old.Email}})
		if err != nil {
			continue
		}
		inv, err := newInvitation(event.Id, inputs[0])
		if err != nil {
			return err
		}
		inv.Responded = utils.Coalesce(old.Responded)
		_, err = db.InvitationsCollection.UpdateOne(ctx, bson.M{"eventId": event.Id, "email": inv.Email}, bson.M{"$setOnInsert": inv}, options.Update().SetUpsert(true))
		if err != nil && !mongo.IsDuplicateKeyError(err) {
			return err
		}
	}
	return nil
}

func syncResponded(ctx context.Context, event *models.Event) error {
	emails := make([]string, 0)
	ids := make([]primitive.ObjectID, 0)
	for _, response := range db.GetEventResponses(event.Id.Hex()) {
		if response.Response != nil && !response.Response.InvitationId.IsZero() {
			ids = append(ids, response.Response.InvitationId)
		} else if response.Response != nil && response.Response.Email != "" {
			emails = append(emails, strings.ToLower(strings.TrimSpace(response.Response.Email)))
		}
	}
	for _, response := range event.SignUpResponses {
		if response != nil && !response.InvitationId.IsZero() {
			ids = append(ids, response.InvitationId)
		} else if response != nil && response.Email != "" {
			emails = append(emails, strings.ToLower(strings.TrimSpace(response.Email)))
		}
	}
	if len(emails) == 0 && len(ids) == 0 {
		return nil
	}
	_, err := db.InvitationsCollection.UpdateMany(ctx, bson.M{"eventId": event.Id, "$or": bson.A{bson.M{"email": bson.M{"$in": emails}}, bson.M{"_id": bson.M{"$in": ids}}}}, bson.M{"$set": bson.M{"responded": true}})
	return err
}

func List(ctx context.Context, event *models.Event) ([]models.Invitation, error) {
	if err := importLegacy(ctx, event); err != nil {
		return nil, err
	}
	if err := syncResponded(ctx, event); err != nil {
		return nil, err
	}
	cursor, err := db.InvitationsCollection.Find(ctx, bson.M{"eventId": event.Id, "removed": bson.M{"$ne": true}}, options.Find().SetSort(bson.D{{Key: "email", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	result := make([]models.Invitation, 0)
	err = cursor.All(ctx, &result)
	return result, err
}

func Add(ctx context.Context, event *models.Event, inputs []Input) (Result, error) {
	inputs, err := Normalize(inputs)
	if err != nil {
		return Result{}, err
	}
	if err := importLegacy(ctx, event); err != nil {
		return Result{}, err
	}
	result := Result{}
	for _, input := range inputs {
		inv, err := newInvitation(event.Id, input)
		if err != nil {
			return result, err
		}
		inv.Status = "pending"
		inv.Kind = "invite"
		inv.QueuedAt = time.Now().UTC()
		update, err := db.InvitationsCollection.UpdateOne(ctx, bson.M{"eventId": event.Id, "email": inv.Email}, bson.M{"$setOnInsert": inv}, options.Update().SetUpsert(true))
		if mongo.IsDuplicateKeyError(err) {
			result.Skipped++
			continue
		}
		if err != nil {
			return result, err
		}
		if update.UpsertedCount == 1 {
			result.Queued++
		} else {
			// Restore removed invitees without reusing their old personal link.
			restored, err := db.InvitationsCollection.UpdateOne(ctx, bson.M{"eventId": event.Id, "email": inv.Email, "removed": true}, bson.M{"$set": bson.M{"removed": false, "responded": false, "greetingName": inv.GreetingName, "message": inv.Message, "token": inv.Token, "status": "pending", "kind": "invite", "queuedAt": inv.QueuedAt, "error": "", "pendingMessage": ""}, "$unset": bson.M{"lastSentAt": "", "leaseUntil": ""}})
			if err != nil {
				return result, err
			}
			if restored.ModifiedCount == 1 {
				result.Queued++
			} else {
				result.Skipped++
			}
		}
	}
	if err := syncResponded(ctx, event); err != nil {
		return result, err
	}
	return result, nil
}

func Remind(ctx context.Context, event *models.Event, emails []string, message string) (Result, error) {
	if len(message) > 5000 {
		return Result{}, errors.New("The reminder message is too long.")
	}
	list, err := List(ctx, event)
	if err != nil {
		return Result{}, err
	}
	selected := make(map[string]bool)
	if len(emails) > 0 {
		inputs := make([]Input, 0, len(emails))
		for _, email := range emails {
			inputs = append(inputs, Input{Email: email})
		}
		normalized, err := Normalize(inputs)
		if err != nil {
			return Result{}, err
		}
		for _, input := range normalized {
			selected[input.Email] = true
		}
	}
	result := Result{}
	for _, inv := range list {
		if len(selected) > 0 && !selected[inv.Email] {
			continue
		}
		if inv.Responded {
			result.Skipped++
			continue
		}
		now := time.Now().UTC()
		cutoff := now.Add(-time.Minute)
		filter := bson.M{
			"_id": inv.Id, "responded": false, "removed": bson.M{"$ne": true},
			"status":   bson.M{"$nin": bson.A{"pending", "sending"}},
			"queuedAt": bson.M{"$lt": cutoff},
			"$or":      bson.A{bson.M{"lastSentAt": nil}, bson.M{"lastSentAt": bson.M{"$lt": cutoff}}},
		}
		update, err := db.InvitationsCollection.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"status": "pending", "kind": "reminder", "pendingMessage": strings.TrimSpace(message), "queuedAt": now, "error": ""}})
		if err != nil {
			return result, err
		}
		if update.ModifiedCount == 1 {
			result.Queued++
		} else {
			result.Skipped++
		}
	}
	return result, nil
}

func MarkResponded(ctx context.Context, eventId primitive.ObjectID, email, token string) error {
	identities := bson.A{}
	if email = strings.ToLower(strings.TrimSpace(email)); email != "" {
		identities = append(identities, bson.M{"email": email})
	}
	if token != "" {
		identities = append(identities, bson.M{"token": token})
	}
	if len(identities) == 0 {
		return nil
	}
	_, err := db.InvitationsCollection.UpdateMany(ctx, bson.M{"eventId": eventId, "$or": identities}, bson.M{"$set": bson.M{"responded": true}})
	return err
}

func Lookup(ctx context.Context, eventId primitive.ObjectID, token string) (*models.Invitation, error) {
	if len(token) != 43 {
		return nil, mongo.ErrNoDocuments
	}
	var inv models.Invitation
	err := db.InvitationsCollection.FindOne(ctx, bson.M{"eventId": eventId, "token": token, "removed": bson.M{"$ne": true}}).Decode(&inv)
	return &inv, err
}

type Deliver func(string, string, string, string) error

// DispatchOne is also used by integration tests with a fake SMTP sender.
// A stale lease is marked failed, not blindly retried: SMTP may have accepted
// a message immediately before a process stopped.
func DispatchOne(ctx context.Context, deliver Deliver) (bool, error) {
	now := time.Now().UTC()
	_, err := db.InvitationsCollection.UpdateMany(ctx, bson.M{"status": "sending", "leaseUntil": bson.M{"$lt": now}}, bson.M{"$set": bson.M{"status": "failed", "error": "Delivery could not be confirmed after a restart. Please retry."}})
	if err != nil {
		return false, err
	}
	var inv models.Invitation
	err = db.InvitationsCollection.FindOneAndUpdate(ctx, bson.M{"status": "pending", "responded": false, "removed": bson.M{"$ne": true}}, bson.M{"$set": bson.M{"status": "sending", "leaseUntil": now.Add(2 * time.Minute)}}, options.FindOneAndUpdate().SetSort(bson.D{{Key: "queuedAt", Value: 1}}).SetReturnDocument(options.After)).Decode(&inv)
	if err == mongo.ErrNoDocuments {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	finish := func(status, errorText string, sent bool) error {
		fields := bson.M{"status": status, "error": errorText}
		if sent {
			fields["lastSentAt"] = time.Now().UTC()
		}
		_, err := db.InvitationsCollection.UpdateOne(ctx, bson.M{"_id": inv.Id, "status": "sending", "queuedAt": inv.QueuedAt}, bson.M{"$set": fields})
		return err
	}
	event := db.GetEventById(inv.EventId.Hex())
	if event == nil || utils.Coalesce(event.IsArchived) || utils.Coalesce(event.IsDeleted) {
		return true, finish("idle", "", false)
	}
	if err := syncResponded(ctx, event); err != nil {
		return true, finish("failed", "Could not check response status. Please retry.", false)
	}
	current, err := Lookup(ctx, event.Id, inv.Token)
	if err != nil {
		return true, finish("failed", "Could not check the invitation. Please retry.", false)
	}
	if current.Responded {
		return true, finish("idle", "", false)
	}
	owner := "Jack"
	if event.OwnerName != nil && strings.TrimSpace(*event.OwnerName) != "" {
		owner = strings.TrimSpace(*event.OwnerName)
	}
	subject := fmt.Sprintf("%s wants your availability: %s", owner, event.Name)
	line := fmt.Sprintf("%s is inviting you to share your availability for <b>%s</b>.", html.EscapeString(owner), html.EscapeString(event.Name))
	message := inv.Message
	if inv.Kind == "reminder" {
		subject = "Reminder: " + event.Name
		line = fmt.Sprintf("A reminder to fill in your availability for <b>%s</b> when you have a moment.", html.EscapeString(event.Name))
		message = inv.PendingMessage
	}
	if message != "" {
		line += "<br><br>" + strings.ReplaceAll(html.EscapeString(message), "\n", "<br>")
	}
	link := strings.TrimRight(utils.GetBaseUrl(), "/") + "/e/" + url.PathEscape(event.GetId()) + "?invite=" + url.QueryEscape(inv.Token)
	body := emailsvc.SimpleBody(inv.GreetingName, line, link, "Add your availability")
	if err := deliver(utils.Coalesce(event.SenderName), inv.Email, subject, body); err != nil {
		logger.StdErr.Printf("invitation delivery failed: %v", err)
		return true, finish("failed", "Email delivery failed. Check SMTP settings and retry.", false)
	}
	return true, finish("sent", "", true)
}

func Start() func() {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			for i := 0; i < 20; i++ {
				worked, err := DispatchOne(ctx, emailsvc.Deliver)
				if err != nil {
					if ctx.Err() == nil {
						logger.StdErr.Printf("invitation worker: %v", err)
					}
					break
				}
				if !worked {
					break
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}
