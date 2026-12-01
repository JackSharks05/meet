// Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
package routes

import (
	"fmt"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/http"
	"schej.it/server/db"
	"schej.it/server/models"
	emailsvc "schej.it/server/services/email"
	"schej.it/server/services/invitations"
	"schej.it/server/utils"
	"strings"
)

func invitationEvent(c *gin.Context, write bool) *models.Event {
	event := db.GetEventByEitherId(c.Param("eventId"))
	if event == nil || utils.Coalesce(event.IsDeleted) {
		c.JSON(404, gin.H{"error": "Poll not found."})
		return nil
	}
	if write && utils.Coalesce(event.IsArchived) {
		c.JSON(409, gin.H{"error": "Archived polls cannot send invitations or reminders."})
		return nil
	}
	return event
}

func listInvitations(c *gin.Context) {
	event := invitationEvent(c, false)
	if event == nil {
		return
	}
	list, err := invitations.List(c.Request.Context(), event)
	if err != nil {
		c.JSON(500, gin.H{"error": "Could not load invitees."})
		return
	}
	c.JSON(200, gin.H{"invitations": list, "mailConfigured": emailsvc.Enabled(), "showWaitingFor": utils.Coalesce(event.ShowWaitingFor), "allowAnonymousEditing": utils.Coalesce(event.AllowAnonymousEditing)})
}

func addInvitations(c *gin.Context) {
	event := invitationEvent(c, true)
	if event == nil {
		return
	}
	payload := struct {
		Invites []invitations.Input `json:"invites"`
	}{}
	if c.ShouldBindJSON(&payload) != nil || len(payload.Invites) == 0 {
		c.JSON(400, gin.H{"error": "Add at least one invitee."})
		return
	}
	normalized, err := invitations.Normalize(payload.Invites)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if !emailsvc.Enabled() {
		c.JSON(503, gin.H{"error": "Email delivery is not configured."})
		return
	}
	result, err := invitations.Add(c.Request.Context(), event, normalized)
	if err != nil {
		c.JSON(500, gin.H{"error": "Could not queue all invitations. Reload the invite list before retrying.", "queued": result.Queued})
		return
	}
	c.JSON(http.StatusAccepted, result)
}

func remindInvitations(c *gin.Context) {
	event := invitationEvent(c, true)
	if event == nil {
		return
	}
	payload := struct {
		Emails  []string `json:"emails"`
		Message string   `json:"message"`
	}{}
	if c.ShouldBindJSON(&payload) != nil {
		c.JSON(400, gin.H{"error": "Invalid reminder request."})
		return
	}
	if !emailsvc.Enabled() {
		c.JSON(503, gin.H{"error": "Email delivery is not configured."})
		return
	}
	result, err := invitations.Remind(c.Request.Context(), event, payload.Emails, payload.Message)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusAccepted, result)
}

func lookupInvitation(c *gin.Context, admin bool) {
	event := db.GetEventByEitherId(c.Param("eventId"))
	if event == nil || utils.Coalesce(event.IsDeleted) || (utils.Coalesce(event.IsArchived) && !admin) {
		c.JSON(404, gin.H{"error": "Invitation not found."})
		return
	}
	inv, err := invitations.Lookup(c.Request.Context(), event.Id, c.Query("token"))
	if err != nil {
		c.JSON(404, gin.H{"error": "Invitation not found."})
		return
	}
	c.JSON(200, gin.H{"email": inv.Email, "greetingName": inv.GreetingName})
}

// Guest projections contain display names and opaque selection IDs only.
func publicWaitingFor(c *gin.Context, admin bool) {
	event := db.GetEventByEitherId(c.Param("eventId"))
	if event == nil || utils.Coalesce(event.IsDeleted) || (utils.Coalesce(event.IsArchived) && !admin) {
		c.JSON(404, gin.H{"error": "Poll not found."})
		return
	}
	visible := utils.Coalesce(event.ShowWaitingFor)
	list := make([]gin.H, 0)
	if visible {
		invites, err := invitations.List(c.Request.Context(), event)
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not load the waiting list."})
			return
		}
		for _, inv := range invites {
			if inv.Responded {
				continue
			}
			name := strings.TrimSpace(inv.GreetingName)
			if name == "" {
				name = fmt.Sprintf("Invited guest %d", len(list)+1)
			}
			list = append(list, gin.H{"id": inv.Id.Hex(), "greetingName": name})
		}
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"invitations": list, "showWaitingFor": visible, "allowAnonymousEditing": utils.Coalesce(event.AllowAnonymousEditing)})
}

func setWaitingVisibility(c *gin.Context) {
	event := invitationEvent(c, false)
	if event == nil {
		return
	}
	var payload struct {
		ShowToGuests *bool `json:"showToGuests"`
	}
	if c.ShouldBindJSON(&payload) != nil || payload.ShowToGuests == nil {
		c.JSON(400, gin.H{"error": "Choose whether guests can see the waiting list."})
		return
	}
	if _, err := db.EventsCollection.UpdateByID(c.Request.Context(), event.Id, bson.M{"$set": bson.M{"showWaitingFor": *payload.ShowToGuests}}); err != nil {
		c.JSON(500, gin.H{"error": "Could not save waiting list visibility."})
		return
	}
	c.JSON(200, gin.H{"showWaitingFor": *payload.ShowToGuests})
}

func editInvitation(c *gin.Context) {
	event := invitationEvent(c, false)
	if event == nil {
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("invitationId"))
	var payload struct {
		GreetingName string `json:"greetingName"`
	}
	if err != nil || c.ShouldBindJSON(&payload) != nil || len(payload.GreetingName) > 200 {
		c.JSON(400, gin.H{"error": "Enter a display name of at most 200 bytes."})
		return
	}
	result, err := db.InvitationsCollection.UpdateOne(c.Request.Context(), bson.M{"_id": id, "eventId": event.Id, "removed": bson.M{"$ne": true}}, bson.M{"$set": bson.M{"greetingName": strings.TrimSpace(payload.GreetingName)}})
	if err != nil {
		c.JSON(500, gin.H{"error": "Could not update the name."})
		return
	}
	if result.MatchedCount == 0 {
		c.JSON(404, gin.H{"error": "Invitee not found."})
		return
	}
	c.JSON(200, gin.H{})
}

func removeInvitation(c *gin.Context) {
	event := invitationEvent(c, false)
	if event == nil {
		return
	}
	id, err := primitive.ObjectIDFromHex(c.Param("invitationId"))
	if err != nil {
		c.JSON(400, gin.H{"error": "Invalid invitee."})
		return
	}
	result, err := db.InvitationsCollection.UpdateOne(c.Request.Context(), bson.M{"_id": id, "eventId": event.Id, "removed": bson.M{"$ne": true}}, bson.M{"$set": bson.M{"removed": true, "status": "idle"}})
	if err != nil {
		c.JSON(500, gin.H{"error": "Could not remove the invitee."})
		return
	}
	if result.MatchedCount == 0 {
		c.JSON(404, gin.H{"error": "Invitee not found."})
		return
	}
	c.JSON(200, gin.H{})
}
