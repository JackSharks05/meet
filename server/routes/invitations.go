// Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
package routes

import (
	"github.com/gin-gonic/gin"
	"net/http"
	"schej.it/server/db"
	"schej.it/server/models"
	emailsvc "schej.it/server/services/email"
	"schej.it/server/services/invitations"
	"schej.it/server/utils"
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
	c.JSON(200, gin.H{"invitations": list, "mailConfigured": emailsvc.Enabled()})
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
