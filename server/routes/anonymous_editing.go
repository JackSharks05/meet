// Added by Jack de Haan, 2026-12-01 (meet fork of Timeful). See NOTICE.
package routes

import (
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"schej.it/server/db"
	"schej.it/server/models"
	"schej.it/server/utils"
)

// Registered only on the private admin listener. Missing means disabled for
// existing polls; publishing a poll does not prevent changing this setting.
func setAnonymousEditing(c *gin.Context) {
	event := invitationEvent(c, false)
	if event == nil {
		return
	}
	var payload struct {
		Enabled *bool `json:"enabled"`
	}
	if c.ShouldBindJSON(&payload) != nil || payload.Enabled == nil || event.Type == models.GROUP {
		c.JSON(400, gin.H{"error": "Choose whether anyone can edit this poll's availability."})
		return
	}
	if _, err := db.EventsCollection.UpdateByID(c.Request.Context(), event.Id, bson.M{"$set": bson.M{"allowAnonymousEditing": *payload.Enabled}}); err != nil {
		c.JSON(500, gin.H{"error": "Could not save anonymous editing."})
		return
	}
	c.JSON(200, gin.H{"allowAnonymousEditing": *payload.Enabled})
}

// Explicit targets allow account responses as well as guests to be edited.
// Only availability is writable: identity, passwords, emails and invitation
// associations remain intact. This never grants event-management permissions.
func updateSharedAvailability(c *gin.Context, event *models.Event, admin bool, target string, availability, ifNeeded []primitive.DateTime, blocks []primitive.ObjectID) {
	if (!admin && !utils.Coalesce(event.AllowAnonymousEditing)) || event.Type == models.GROUP {
		c.JSON(403, gin.H{"error": "Anonymous editing is disabled. Reload the poll to edit with your password."})
		return
	}
	ctx := c.Request.Context()
	if utils.Coalesce(event.IsSignUpForm) {
		response := event.SignUpResponses[target]
		if response == nil {
			c.JSON(404, gin.H{"error": "Response not found."})
			return
		}
		// Transform just the selected value atomically. Literal keys also support
		// guest names containing dots without treating them as database paths.
		_, err := db.EventsCollection.UpdateByID(ctx, event.Id, mongo.Pipeline{bson.D{{Key: "$set", Value: bson.M{
			"signUpResponses": bson.M{"$arrayToObject": bson.M{"$map": bson.M{
				"input": bson.M{"$objectToArray": "$signUpResponses"}, "as": "entry",
				"in": bson.M{"k": "$$entry.k", "v": bson.M{"$cond": bson.A{
					bson.M{"$eq": bson.A{"$$entry.k", bson.M{"$literal": target}}},
					bson.M{"$mergeObjects": bson.A{"$$entry.v", bson.M{"signUpBlockIds": bson.M{"$literal": blocks}}}},
					"$$entry.v",
				}}},
			}}},
		}}}})
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save availability."})
			return
		}
	} else {
		result, err := db.EventResponsesCollection.UpdateOne(ctx, bson.M{"eventId": event.Id, "userId": target}, bson.M{"$set": bson.M{"response.availability": availability, "response.ifNeeded": ifNeeded}})
		if err != nil {
			c.JSON(500, gin.H{"error": "Could not save availability."})
			return
		}
		if result.MatchedCount == 0 {
			c.JSON(404, gin.H{"error": "Response not found."})
			return
		}
	}
	c.JSON(200, gin.H{})
}
