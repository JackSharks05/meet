/* The /events group contains all the routes to get and edit events */
package routes

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"schej.it/server/db"
	"schej.it/server/errs"
	"schej.it/server/logger"
	"schej.it/server/middleware"
	"schej.it/server/models"
	"schej.it/server/responses"
	"schej.it/server/services/calendar"
	emailsvc "schej.it/server/services/email"
	"schej.it/server/services/gcloud"
	"schej.it/server/services/invitations"
	"schej.it/server/services/listmonk"
	"schej.it/server/utils"
)

// Modified by Jack de Haan, 2026 (meet fork of Timeful). See NOTICE.
// Respondent-facing routes are registered on both listeners. Event management
// (create/edit/delete/duplicate/archive/decline + calendar overlay) is
// registered ONLY on the admin listener, so the public listener cannot create
// or modify events. Guest response changes require their password publicly by default;
// the operator may enable anonymous availability editing per poll.
// the private admin listener may edit or delete any guest without a password.
func InitEvents(router *gin.RouterGroup, admin bool) {
	eventRouter := router.Group("/events")

	// Respondent-facing routes (public + admin). getEvent/updateEventResponse take
	// the `admin` flag so archived polls 404 on the public listener but stay live
	// on the admin/tailnet one. Added by Jack de Haan, 2026 (meet fork of Timeful).
	eventRouter.GET("/:eventId", func(c *gin.Context) { getEvent(c, admin) })
	eventRouter.GET("/:eventId/responses", func(c *gin.Context) { getResponses(c, admin) })
	eventRouter.POST("/:eventId/response", func(c *gin.Context) { updateEventResponse(c, admin) })
	eventRouter.DELETE("/:eventId/response", func(c *gin.Context) { deleteEventResponse(c, admin) })
	eventRouter.POST("/:eventId/rename-user", func(c *gin.Context) { renameUser(c, admin) })
	eventRouter.POST("/:eventId/verify-guest", func(c *gin.Context) { verifyGuestPassword(c, admin) })
	eventRouter.POST("/:eventId/responded", userResponded)
	eventRouter.GET("/:eventId/invitation", func(c *gin.Context) { lookupInvitation(c, admin) })
	eventRouter.GET("/:eventId/waiting-for", func(c *gin.Context) { publicWaitingFor(c, admin) })

	if !admin {
		return
	}

	// Event-management routes (admin listener only — bound to the tailnet).
	// Modified by Jack de Haan, 2026 (meet fork of Timeful). See NOTICE.
	// createEvent no longer requires a meet sign-in: the operator creates events
	// from Mensa over the tailnet, so the protection is network isolation (this
	// listener is never exposed publicly) rather than a session. createEvent
	// already handles the no-session case (owner is left unset).
	eventRouter.POST("", createEvent)
	// List/delete are auth-free on the admin listener (tailnet-protected) so the
	// operator can manage their Mensa-created events, which have no owner session.
	eventRouter.GET("", listOperatorEvents)
	eventRouter.GET("/:eventId/invites", listInvitations)
	eventRouter.POST("/:eventId/invites", addInvitations)
	eventRouter.PATCH("/:eventId/invites/:invitationId", editInvitation)
	eventRouter.DELETE("/:eventId/invites/:invitationId", removeInvitation)
	eventRouter.PUT("/:eventId/waiting-for", setWaitingVisibility)
	eventRouter.PUT("/:eventId/anonymous-editing", setAnonymousEditing)
	eventRouter.POST("/:eventId/reminders", remindInvitations)
	eventRouter.DELETE("/:eventId", deleteOperatorEvent)
	// editEvent is also auth-free on the tailnet — the operator has no meet
	// sign-in, and the handler already treats owner-less events as editable.
	eventRouter.PUT("/:eventId", editEvent)
	eventRouter.POST("/:eventId/decline", middleware.AuthRequired(), declineInvite)
	eventRouter.GET("/:eventId/calendar-availabilities", middleware.AuthRequired(), getCalendarAvailabilities)
	eventRouter.POST("/:eventId/duplicate", middleware.AuthRequired(), duplicateEvent)
	// Archive is auth-free on the tailnet (like list/delete) — renames the slug to
	// free the original and hides the poll from the public listener.
	eventRouter.POST("/:eventId/archive", archiveOperatorEvent)
}

// @Summary Creates a new event
// @Tags events
// @Accept json
// @Produce json
// @Param payload body object{name=string,duration=float32,dates=[]string,type=models.EventType,isSignUpForm=bool,signUpBlocks=[]models.SignUpBlock,notificationsEnabled=bool,blindAvailabilityEnabled=bool,daysOnly=bool,remindees=[]string,sendEmailAfterXResponses=int,when2meetHref=string,timeIncrement=int,attendees=[]string} true "Object containing info about the event to create"
// @Success 201 {object} object{eventId=string}
// @Router /events [post]
func createEvent(c *gin.Context) {
	payload := struct {
		// Required parameters
		Name     string               `json:"name" binding:"required"`
		Duration *float32             `json:"duration" binding:"required"`
		Dates    []primitive.DateTime `json:"dates" binding:"required"`
		Type     models.EventType     `json:"type" binding:"required"`

		// Optional custom slug (like a shortlink) + host display name + email
		// "From" name. Added by Jack de Haan, 2026 (meet fork of Timeful). See NOTICE.
		ShortId    *string `json:"shortId"`
		OwnerName  *string `json:"ownerName"`
		SenderName *string `json:"senderName"`

		// Rich invites: each can carry a greeting name + custom message appended
		// to the invite. Preferred over the plain Remindees list when present.
		Invites        []invitations.Input `json:"invites"`
		InviteMessage  string              `json:"inviteMessage"`
		ShowWaitingFor *bool               `json:"showWaitingFor"`

		// Only for specific times for specific dates events
		HasSpecificTimes *bool                `json:"hasSpecificTimes"`
		Times            []primitive.DateTime `json:"times"`

		// PostHog ID for the event creator
		CreatorPosthogId *string `json:"creatorPosthogId"`

		// Only for sign up form events
		IsSignUpForm *bool                 `json:"isSignUpForm"`
		SignUpBlocks *[]models.SignUpBlock `json:"signUpBlocks"`

		// Only for events (not groups)
		StartOnMonday            *bool    `json:"startOnMonday"`
		NotificationsEnabled     *bool    `json:"notificationsEnabled"`
		BlindAvailabilityEnabled *bool    `json:"blindAvailabilityEnabled"`
		DaysOnly                 *bool    `json:"daysOnly"`
		Remindees                []string `json:"remindees"`
		SendEmailAfterXResponses *int     `json:"sendEmailAfterXResponses"`
		When2meetHref            *string  `json:"when2meetHref"`
		CollectEmails            *bool    `json:"collectEmails"`
		TimeIncrement            *int     `json:"timeIncrement"`

		// Only for availability groups
		Attendees []string `json:"attendees"`
	}{}
	if err := c.Bind(&payload); err != nil {
		fmt.Println(err)
		return
	}
	session := sessions.Default(c)

	// If user logged in, set owner id to their user id, otherwise set owner id to nil
	userIdInterface := session.Get("userId")
	userId, signedIn := userIdInterface.(string)
	var user *models.User
	var ownerId primitive.ObjectID
	if signedIn {
		ownerId = utils.StringToObjectID(userId)
		user = db.GetUserById(userId)
	} else {
		ownerId = primitive.NilObjectID
	}

	// Construct event object
	numResponses := 0
	event := models.Event{
		Id:                       primitive.NewObjectID(),
		OwnerId:                  ownerId,
		OwnerName:                payload.OwnerName,
		SenderName:               payload.SenderName,
		ShowWaitingFor:           payload.ShowWaitingFor,
		CreatorPosthogId:         payload.CreatorPosthogId,
		Name:                     payload.Name,
		Duration:                 payload.Duration,
		Dates:                    payload.Dates,
		HasSpecificTimes:         payload.HasSpecificTimes,
		Times:                    payload.Times,
		IsSignUpForm:             payload.IsSignUpForm,
		SignUpBlocks:             payload.SignUpBlocks,
		StartOnMonday:            payload.StartOnMonday,
		NotificationsEnabled:     payload.NotificationsEnabled,
		BlindAvailabilityEnabled: payload.BlindAvailabilityEnabled,
		DaysOnly:                 payload.DaysOnly,
		SendEmailAfterXResponses: payload.SendEmailAfterXResponses,
		When2meetHref:            payload.When2meetHref,
		CollectEmails:            payload.CollectEmails,
		TimeIncrement:            payload.TimeIncrement,
		Type:                     payload.Type,
		SignUpResponses:          make(map[string]*models.SignUpResponse),
		NumResponses:             &numResponses,
	}

	// Short id: use the custom slug if one was provided (and is free), otherwise
	// generate a random one. Added by Jack de Haan, 2026 (meet fork of Timeful).
	if payload.ShortId != nil && strings.TrimSpace(*payload.ShortId) != "" {
		slug := slugify(*payload.ShortId)
		if slug == "" {
			c.JSON(http.StatusBadRequest, responses.Error{Error: "invalid-slug"})
			return
		}
		if db.GetEventByShortId(slug) != nil {
			c.JSON(http.StatusConflict, responses.Error{Error: "slug-taken"})
			return
		}
		event.ShortId = &slug
	} else {
		shortId := db.GenerateShortEventId(event.Id)
		event.ShortId = &shortId
	}

	// Validate invitations before creating the poll; queue them only after it exists.
	inviteInputs := append([]invitations.Input{}, payload.Invites...)
	for _, email := range payload.Remindees {
		inviteInputs = append(inviteInputs, invitations.Input{Email: email, Message: payload.InviteMessage})
	}
	inviteInputs, inviteErr := invitations.Normalize(inviteInputs)
	if inviteErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": inviteErr.Error()})
		return
	}
	if len(inviteInputs) > 0 && !emailsvc.Enabled() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Email delivery is not configured."})
		return
	}

	attendees := make([]models.Attendee, 0)
	if payload.Type == models.GROUP {

		if signedIn {
			// 	// Add event owner to group by default
			// 	enabledCalendars := make(map[string][]string)
			// 	for email, calendarAccount := range user.CalendarAccounts {
			// 		if utils.Coalesce(calendarAccount.Enabled) {
			// 			enabledCalendars[email] = make([]string, 0)
			// 			for calendarId, subCalendar := range utils.Coalesce(calendarAccount.SubCalendars) {
			// 				if utils.Coalesce(subCalendar.Enabled) {
			// 					enabledCalendars[email] = append(enabledCalendars[email], calendarId)
			// 				}
			// 			}
			// 		}
			// 	}
			// 	event.Responses[user.Id.Hex()] = &models.Response{
			// 		UserId:                  user.Id,
			// 		UseCalendarAvailability: utils.TruePtr(),
			// 		EnabledCalendars:        &enabledCalendars,
			// 	}

			// Add owner as attendee
			attendees = append(attendees, models.Attendee{Email: user.Email, Declined: utils.FalsePtr(), EventId: event.Id})
		}

		// Add attendees and send email
		if len(payload.Attendees) > 0 {
			// Determine owner name
			var ownerName string
			if signedIn {
				ownerName = user.FirstName
			} else {
				ownerName = "JdH"
			}

			// Add attendees to attendees array and send invite emails
			availabilityGroupInviteEmailId := 9
			for _, email := range payload.Attendees {
				listmonk.SendEmailAddSubscriberIfNotExist(email, availabilityGroupInviteEmailId, bson.M{
					"ownerName": ownerName,
					"groupName": event.Name,
					"groupUrl":  fmt.Sprintf("%s/g/%s", utils.GetBaseUrl(), event.GetId()),
				}, false)
				attendees = append(attendees, models.Attendee{Email: email, Declined: utils.FalsePtr(), EventId: event.Id})
			}

		}

		for _, attendee := range attendees {
			db.AttendeesCollection.InsertOne(context.Background(), attendee)
		}
	}

	// Insert event
	result, err := db.EventsCollection.InsertOne(context.Background(), event)
	if err != nil {
		logger.StdErr.Panicln(err)
	}
	insertedId := result.InsertedID.(primitive.ObjectID).Hex()

	// Send slackbot message
	// var creator string
	if signedIn {
		// creator = fmt.Sprintf("%s %s (%s)", user.FirstName, user.LastName, user.Email)
		user.NumEventsCreated++
		db.UsersCollection.UpdateOne(context.Background(), bson.M{"_id": ownerId}, bson.M{"$set": user})
	} else {
		// creator = "Guest :face_with_open_eyes_and_hand_over_mouth:"
	}
	// slackbot.SendEventCreatedMessage(insertedId, creator, event, len(attendees))

	resultBody := gin.H{"eventId": insertedId, "shortId": event.ShortId}
	if len(inviteInputs) > 0 {
		queued, err := invitations.Add(c.Request.Context(), &event, inviteInputs)
		resultBody["invitations"] = queued
		if err != nil {
			resultBody["invitationError"] = "The poll was created, but not all invitations were queued. Open Invite & remind to check and retry."
		}
	}
	c.JSON(http.StatusCreated, resultBody)
}

// @Summary Edits an event based on its id
// @Tags events
// @Produce json
// @Param eventId path string true "Event ID"
// @Param payload body object{name=string,description=string,duration=float32,dates=[]string,type=models.EventType,signUpBlocks=[]models.SignUpBlock,notificationsEnabled=bool,blindAvailabilityEnabled=bool,daysOnly=bool,remindees=[]string,sendEmailAfterXResponses=int,attendees=[]string} true "Object containing info about the event to update"
// @Success 200
// @Router /events/{eventId} [put]
func editEvent(c *gin.Context) {
	payload := struct {
		// Required parameters
		Name     string               `json:"name" binding:"required"`
		Duration *float32             `json:"duration" binding:"required"`
		Dates    []primitive.DateTime `json:"dates" binding:"required"`
		Type     models.EventType     `json:"type" binding:"required"`

		// Only for specific times for specific dates events
		HasSpecificTimes *bool                `json:"hasSpecificTimes"`
		Times            []primitive.DateTime `json:"times"`

		// For both events and groups
		Description *string `json:"description"`

		// Only for sign up form events
		SignUpBlocks *[]models.SignUpBlock `json:"signUpBlocks"`

		// Only for events (not groups)
		StartOnMonday            *bool    `json:"startOnMonday"`
		NotificationsEnabled     *bool    `json:"notificationsEnabled"`
		BlindAvailabilityEnabled *bool    `json:"blindAvailabilityEnabled"`
		DaysOnly                 *bool    `json:"daysOnly"`
		Remindees                []string `json:"remindees"`
		SendEmailAfterXResponses *int     `json:"sendEmailAfterXResponses"`
		CollectEmails            *bool    `json:"collectEmails"`

		// Only for availability groups
		Attendees []string `json:"attendees"`
	}{}
	if err := c.Bind(&payload); err != nil {
		logger.StdErr.Println(err)
		return
	}

	eventId := c.Param("eventId")
	event := db.GetEventByEitherId(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}

	// If user logged in, set owner id to their user id, otherwise set owner id to nil
	session := sessions.Default(c)
	userIdInterface := session.Get("userId")
	userId, signedIn := userIdInterface.(string)
	var ownerId primitive.ObjectID
	if signedIn {
		ownerId = utils.StringToObjectID(userId)
	} else {
		ownerId = primitive.NilObjectID
	}

	// If event has an owner id, check if user has permissions to edit event
	if event.OwnerId != primitive.NilObjectID {
		if event.OwnerId != ownerId {
			c.JSON(http.StatusForbidden, responses.Error{Error: errs.UserNotEventOwner})
			return
		}
	}

	// Update event
	event.Name = payload.Name
	event.Description = payload.Description
	event.Duration = payload.Duration
	event.Dates = payload.Dates
	event.Times = payload.Times
	event.HasSpecificTimes = payload.HasSpecificTimes
	event.SignUpBlocks = payload.SignUpBlocks
	event.StartOnMonday = payload.StartOnMonday
	event.NotificationsEnabled = payload.NotificationsEnabled
	event.BlindAvailabilityEnabled = payload.BlindAvailabilityEnabled
	event.DaysOnly = payload.DaysOnly
	event.SendEmailAfterXResponses = payload.SendEmailAfterXResponses
	event.CollectEmails = payload.CollectEmails
	event.Type = payload.Type

	// Update remindees
	if payload.Remindees != nil && (event.Type == models.DOW || event.Type == models.SPECIFIC_DATES) {
		origRemindees := utils.Coalesce(event.Remindees)
		updatedRemindees := make([]models.Remindee, 0)
		added, removed, kept := utils.FindAddedRemovedKept(payload.Remindees, utils.Map(origRemindees, func(r models.Remindee) string { return r.Email }))

		// Determine owner name
		var ownerName string
		if event.OwnerId == primitive.NilObjectID {
			ownerName = "JdH"
		} else {
			owner := db.GetUserById(event.OwnerId.Hex())
			ownerName = owner.FirstName
		}

		for _, keptEmail := range kept {
			updatedRemindees = append(updatedRemindees, origRemindees[keptEmail.Index])
		}

		for _, addedEmail := range added {
			// Schedule email tasks
			taskIds := gcloud.CreateEmailTask(addedEmail.Value, ownerName, event.Name, event.GetId())
			updatedRemindees = append(updatedRemindees, models.Remindee{
				Email:     addedEmail.Value,
				TaskIds:   taskIds,
				Responded: utils.FalsePtr(),
			})
		}

		for _, removedEmail := range removed {
			// Delete email tasks
			for _, taskId := range origRemindees[removedEmail.Index].TaskIds {
				gcloud.DeleteEmailTask(taskId)
			}
		}

		event.Remindees = &updatedRemindees
	}

	// Update attendees
	if event.Type == models.GROUP {
		origAttendees := db.GetAttendees(event.Id.Hex())
		added, removed, kept := utils.FindAddedRemovedKept(payload.Attendees, utils.Map(origAttendees, func(a models.Attendee) string { return a.Email }))

		// Determine owner name
		var ownerName string
		var owner *models.User
		if event.OwnerId != primitive.NilObjectID {
			owner = db.GetUserById(event.OwnerId.Hex())
			ownerName = owner.FirstName
		} else {
			ownerName = "JdH"
		}

		if len(removed) > 0 {
			eventResponses := db.GetEventResponses(event.Id.Hex())

			// Remove user from responses map
			for _, removedEmail := range removed {
				// Only delete response if it isn't the owner of the group
				if removedEmail.Value != utils.Coalesce(owner).Email {
					removedUser := db.GetUserByEmail(removedEmail.Value)
					if removedUser != nil {
						// Remove response from array
						for i := range eventResponses {
							if eventResponses[i].UserId == removedUser.Id.Hex() {
								db.EventResponsesCollection.DeleteOne(context.Background(), bson.M{
									"_id": eventResponses[i].Id,
								})
								*event.NumResponses--
								break
							}
						}
					}

					// Remove attendee from attendees collection
					db.AttendeesCollection.DeleteOne(context.Background(), bson.M{
						"email":   removedEmail.Value,
						"eventId": event.Id,
					})
				}
			}
		}

		for _, addedEmail := range added {
			// Send invite email
			availabilityGroupInviteEmailId := 9
			listmonk.SendEmailAddSubscriberIfNotExist(addedEmail.Value, availabilityGroupInviteEmailId, bson.M{
				"ownerName": ownerName,
				"groupName": event.Name,
				"groupUrl":  fmt.Sprintf("%s/g/%s", utils.GetBaseUrl(), event.GetId()),
			}, false)
			db.AttendeesCollection.InsertOne(context.Background(), models.Attendee{
				Email:    addedEmail.Value,
				Declined: utils.FalsePtr(),
				EventId:  event.Id,
			})
		}

		// Send group update emails
		if len(added) > 0 {
			emails := utils.Map(added, func(a utils.ElementWithIndex[string]) string { return a.Value })
			addedAttendeeEmailId := 11

			for _, keptEmail := range kept {
				listmonk.SendEmailAddSubscriberIfNotExist(keptEmail.Value, addedAttendeeEmailId, bson.M{
					"ownerName": ownerName,
					"groupName": event.Name,
					"groupUrl":  fmt.Sprintf("%s/g/%s", utils.GetBaseUrl(), event.GetId()),
					"emails":    emails,
				}, false)
			}
		}
	}

	// Update event object
	_, err := db.EventsCollection.UpdateOne(
		context.Background(),
		bson.M{
			"_id": event.Id,
		},
		bson.M{
			"$set": eventWithoutWaitingVisibility(event),
		},
	)

	if err != nil {
		logger.StdErr.Panicln(err)
	}

	c.Status(http.StatusOK)
}

// @Summary Gets an event based on its id
// @Tags events
// @Produce json
// @Param eventId path string true "Event ID"
// @Success 200 {object} models.Event
// @Router /events/{eventId} [get]
func getEvent(c *gin.Context, admin bool) {
	eventId := c.Param("eventId")
	event := db.GetEventByEitherId(eventId)

	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}
	// Archived polls are hidden from the public listener (their public link dies)
	// but remain visible on the admin/tailnet listener for historical reference.
	// Modified by Jack de Haan, 2026 (meet fork of Timeful). See NOTICE.
	if utils.Coalesce(event.IsArchived) && !admin {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}
	eventResponses := db.GetEventResponses(event.Id.Hex())

	// Convert to old format for backward compatibility
	utils.ConvertEventToOldFormat(event, eventResponses)

	// Convert responses to map format for JSON response
	responsesMap := getResponsesMap(eventResponses)

	// Populate user fields
	for userId, response := range responsesMap {
		user := db.GetUserById(userId)
		if user == nil {
			if len(response.Name) == 0 {
				// User was deleted
				delete(responsesMap, userId)
				continue
			} else {
				// User is guest
				userId = response.Name
				response.User = &models.User{
					FirstName: response.Name,
					Email:     response.Email,
				}
			}
		} else {
			response.User = user
			response.User.CalendarAccounts = nil
		}
		responsesMap[userId] = response

		// Remove availability arrays
		responsesMap[userId].Availability = nil
		responsesMap[userId].IfNeeded = nil
		responsesMap[userId].ManualAvailability = nil
	}

	// Populate sign up form fields
	for userId, response := range event.SignUpResponses {
		response.PasswordProtected = response.PasswordHash != ""
		user := db.GetUserById(userId)
		if user == nil {
			if len(response.Name) == 0 {
				// User was deleted
				delete(event.SignUpResponses, userId)
				continue
			} else {
				// User is guest
				userId = response.Name
				response.User = &models.User{
					FirstName: response.Name,
					Email:     response.Email,
				}
			}
		} else {
			response.User = user
		}
		event.SignUpResponses[userId] = response
	}

	if event.Type == models.GROUP {
		attendees := db.GetAttendees(event.Id.Hex())
		event.Attendees = &attendees
	}

	// Invitation and collected email addresses are private even when names are shared.
	if !admin {
		event.Remindees = nil
		for _, response := range responsesMap {
			response.Email = ""
			if response.User != nil {
				response.User.Email = ""
			}
		}
		for _, response := range event.SignUpResponses {
			response.Email = ""
			if response.User != nil {
				response.User.Email = ""
			}
		}
	}
	// Create a copy of the event with responses in map format
	c.JSON(http.StatusOK, event)
}

// @Summary Gets responses for an event, filtering availability to be within the date ranges
// @Tags events
// @Produce json
// @Param eventId path string true "Event ID"
// @Param timeMin query string true "Lower bound for start time to filter availability by"
// @Param timeMax query string true "Upper bound for end time to filter availability by"
// @Success 200 {object} map[string]models.Response
// @Router /events/{eventId}/responses [get]
func getResponses(c *gin.Context, admin bool) {
	// Bind query parameters
	payload := struct {
		TimeMin time.Time `form:"timeMin" binding:"required"`
		TimeMax time.Time `form:"timeMax" binding:"required"`
	}{}
	if err := c.Bind(&payload); err != nil {
		return
	}

	// Fetch event
	eventId := c.Param("eventId")
	event := db.GetEventByEitherId(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}

	// Convert to map format and filter availability
	eventResponses := db.GetEventResponses(event.Id.Hex())
	responsesMap := getResponsesMap(eventResponses)

	// Filter availability slice based on timeMin and timeMax
	for userId, response := range responsesMap {
		if !admin {
			response.Email = ""
			if response.User != nil {
				response.User.Email = ""
			}
		}
		subsetAvailability := make([]primitive.DateTime, 0)
		for _, timestamp := range response.Availability {
			if timestamp.Time().Compare(payload.TimeMin) >= 0 && timestamp.Time().Compare(payload.TimeMax) <= 0 {
				subsetAvailability = append(subsetAvailability, timestamp)
			}
		}
		response.Availability = subsetAvailability

		subsetIfNeeded := make([]primitive.DateTime, 0)
		for _, timestamp := range response.IfNeeded {
			if timestamp.Time().Compare(payload.TimeMin) >= 0 && timestamp.Time().Compare(payload.TimeMax) <= 0 {
				subsetIfNeeded = append(subsetIfNeeded, timestamp)
			}
		}
		response.IfNeeded = subsetIfNeeded

		subsetManualAvailability := make(map[primitive.DateTime][]primitive.DateTime)
		for timestamp := range utils.Coalesce(response.ManualAvailability) {
			if timestamp.Time().Compare(payload.TimeMin) >= 0 && timestamp.Time().Compare(payload.TimeMax) <= 0 {
				subsetManualAvailability[timestamp] = (*response.ManualAvailability)[timestamp]
			}
		}
		response.ManualAvailability = &subsetManualAvailability
		responsesMap[userId] = response
	}

	c.JSON(http.StatusOK, responsesMap)
}

// @Summary Updates the current user's availability
// @Tags events
// @Accept json
// @Produce json
// @Param eventId path string true "Event ID"
// @Param payload body object{availability=[]string,ifNeeded=[]string,guest=bool,name=string,useCalendarAvailability=bool,enabledCalendars=map[string][]string,manualAvailability=map[string][]string,calendarOptions=models.CalendarOptions,signUpBlockIds=[]string} true "Object containing info about the event response to update"
// @Success 200
// @Router /events/{eventId}/response [post]
func updateEventResponse(c *gin.Context, admin bool) {
	payload := struct {
		Availability []primitive.DateTime `json:"availability"`
		IfNeeded     []primitive.DateTime `json:"ifNeeded"`

		// Guest information
		Guest        *bool  `json:"guest" binding:"required"`
		Name         string `json:"name"`
		Email        string `json:"email"`
		Password     string `json:"password"`
		InviteToken  string `json:"inviteToken"`
		WaitingForId string `json:"waitingForId"`
		ResponseId   string `json:"responseId"`

		// Calendar availability variables for Availability Groups feature
		UseCalendarAvailability *bool                                        `json:"useCalendarAvailability"`
		EnabledCalendars        *map[string][]string                         `json:"enabledCalendars"`
		ManualAvailability      *map[primitive.DateTime][]primitive.DateTime `json:"manualAvailability"`
		CalendarOptions         *models.CalendarOptions                      `json:"calendarOptions"`

		// Sign up form variables
		SignUpBlockIds []primitive.ObjectID `json:"signUpBlockIds"`
	}{}
	if err := c.Bind(&payload); err != nil {
		return
	}
	session := sessions.Default(c)
	eventId := c.Param("eventId")
	event := db.GetEventByEitherId(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}
	// Archived polls reject responses on the public listener (their link is dead).
	if utils.Coalesce(event.IsArchived) && !admin {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}
	// Explicit editing changes availability only, preserving identity, contact
	// details, invitation tracking, and passwords (including account responses).
	if payload.ResponseId != "" {
		updateSharedAvailability(c, event, admin, payload.ResponseId, payload.Availability, payload.IfNeeded, payload.SignUpBlockIds)
		return
	}
	eventResponses := db.GetEventResponses(event.Id.Hex())

	// Modified by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
	var invitationId primitive.ObjectID
	if payload.InviteToken != "" {
		inv, err := invitations.Lookup(c.Request.Context(), event.Id, payload.InviteToken)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "This invitation link is invalid. Open the original invitation email or use the poll link."})
			return
		}
		payload.Email = inv.Email
		invitationId = inv.Id
	} else if payload.WaitingForId != "" {
		selectedId, err := primitive.ObjectIDFromHex(payload.WaitingForId)
		if err != nil || (!admin && !utils.Coalesce(event.ShowWaitingFor)) {
			c.JSON(400, gin.H{"error": "This waiting list selection is unavailable. Reload the poll and try again."})
			return
		}
		var inv models.Invitation
		if err := db.InvitationsCollection.FindOne(c.Request.Context(), bson.M{"_id": selectedId, "eventId": event.Id, "removed": bson.M{"$ne": true}, "responded": false}).Decode(&inv); err != nil {
			c.JSON(400, gin.H{"error": "This person is no longer waiting. Reload the poll and try again."})
			return
		}
		invitationId = inv.Id
	}
	// Authenticate before changing availability, sign-up blocks, or notifications.
	guestHash := ""
	if *payload.Guest {
		if !validGuestName(c, payload.Name) {
			return
		}
		existingHash, exists := guestResponseHash(event, payload.Name)
		if exists {
			if !admin && utils.Coalesce(event.AllowAnonymousEditing) {
				updateSharedAvailability(c, event, false, payload.Name, payload.Availability, payload.IfNeeded, payload.SignUpBlockIds)
				return
			}
			if !checkGuestPassword(c, existingHash, payload.Password, admin) {
				return
			}
			guestHash = existingHash
		} else {
			var ok bool
			guestHash, ok = newGuestPassword(c, payload.Password)
			if !ok {
				return
			}
		}
	}

	var userIdString string
	var userHasResponded bool
	if !utils.Coalesce(event.IsSignUpForm) {
		// Populate response differently if guest vs signed in user
		var response models.Response
		if *payload.Guest {
			userIdString = payload.Name

			response = models.Response{
				Name:         payload.Name,
				PasswordHash: guestHash,
				InvitationId: invitationId,
				Email:        payload.Email,
				Availability: payload.Availability,
				IfNeeded:     payload.IfNeeded,
			}
		} else {
			userIdInterface := session.Get("userId")
			if userIdInterface == nil {
				c.JSON(http.StatusUnauthorized, responses.Error{Error: errs.NotSignedIn})
				c.Abort()
				return
			}
			userIdString = userIdInterface.(string)
			userId := utils.StringToObjectID(userIdString)

			response = models.Response{
				UserId:                  userId,
				Availability:            payload.Availability,
				IfNeeded:                payload.IfNeeded,
				UseCalendarAvailability: payload.UseCalendarAvailability,
				EnabledCalendars:        payload.EnabledCalendars,
				CalendarOptions:         payload.CalendarOptions,
			}

			if event.Type == models.GROUP {
				user := db.GetUserById(userIdString)

				// Set declined to false (in case user declined group in the past)
				if user != nil {
					db.AttendeesCollection.UpdateOne(context.Background(), bson.M{
						"email":   user.Email,
						"eventId": event.Id,
					}, bson.M{
						"$set": bson.M{
							"declined": false,
						},
					})
				}

				// Update manual availability
				_, existingResponse := findResponse(eventResponses, userIdString)
				if existingResponse != nil {
					response.ManualAvailability = existingResponse.ManualAvailability
				}
				if response.ManualAvailability == nil {
					manualAvailability := make(map[primitive.DateTime][]primitive.DateTime)
					response.ManualAvailability = &manualAvailability
				}

				// Replace availability on days that already exist in manual availability map
				for day := range utils.Coalesce(response.ManualAvailability) {
					for payloadDay, availableTimes := range utils.Coalesce(payload.ManualAvailability) {
						// Check if day is between start and end times of the payload day
						endTime := payloadDay.Time().Add(time.Duration(*event.Duration) * time.Hour)
						if day.Time().Compare(payloadDay.Time()) >= 0 && day.Time().Compare(endTime) <= 0 {
							// Replace availability with updated availability
							delete(*response.ManualAvailability, day)
							(*response.ManualAvailability)[payloadDay] = availableTimes
							delete(*payload.ManualAvailability, payloadDay)
							break
						}
					}

					// Break if no more items in manual availability
					if len(utils.Coalesce(payload.ManualAvailability)) == 0 {
						break
					}
				}

				// Add the rest of manual availability that was not replaced
				for day, availableTimes := range utils.Coalesce(payload.ManualAvailability) {
					(*response.ManualAvailability)[day] = availableTimes
				}
			}
		}

		// Check if user has responded to event before (edit response) or not (new response)
		idx, _ := findResponse(eventResponses, userIdString)
		userHasResponded = idx != -1

		// Update event responses
		if userHasResponded {
			if response.InvitationId.IsZero() {
				response.InvitationId = eventResponses[idx].Response.InvitationId
			}
			if response.Email == "" {
				response.Email = eventResponses[idx].Response.Email
			}
			if invitationId.IsZero() {
				invitationId = response.InvitationId
			}
			_, err := db.EventResponsesCollection.UpdateOne(context.Background(), bson.M{
				"_id": eventResponses[idx].Id,
			}, bson.M{
				"$set": bson.M{
					"response": &response,
				},
			})
			if err != nil {
				c.JSON(http.StatusInternalServerError, responses.Error{Error: "Could not save the response."})
				return
			}
		} else {
			_, err := db.EventResponsesCollection.InsertOne(context.Background(), models.EventResponse{
				UserId:   userIdString,
				Response: &response,
				EventId:  event.Id,
			})
			if err != nil {
				if mongo.IsDuplicateKeyError(err) {
					c.JSON(http.StatusConflict, responses.Error{Error: "This name was just taken. Choose another name or edit the existing response with its password."})
				} else {
					c.JSON(http.StatusInternalServerError, responses.Error{Error: "Could not save the response."})
				}
				return
			}
			*event.NumResponses++
		}
	} else {
		var response models.SignUpResponse
		var userIdString string
		// Populate response differently if guest vs signed in user
		if *payload.Guest {
			userIdString = payload.Name

			response = models.SignUpResponse{
				PasswordHash:   guestHash,
				InvitationId:   invitationId,
				SignUpBlockIds: payload.SignUpBlockIds,
				Name:           payload.Name,
				Email:          payload.Email,
			}
		} else {
			userIdInterface := session.Get("userId")
			if userIdInterface == nil {
				c.JSON(http.StatusUnauthorized, responses.Error{Error: errs.NotSignedIn})
				c.Abort()
				return
			}
			userIdString = userIdInterface.(string)

			response = models.SignUpResponse{
				SignUpBlockIds: payload.SignUpBlockIds,
				UserId:         utils.StringToObjectID(userIdString),
			}
		}

		// Check if user has responded to event before (edit response) or not (new response)
		_, userHasResponded = event.SignUpResponses[userIdString]
		if userHasResponded {
			if response.InvitationId.IsZero() {
				response.InvitationId = event.SignUpResponses[userIdString].InvitationId
			}
			if response.Email == "" {
				response.Email = event.SignUpResponses[userIdString].Email
			}
			if invitationId.IsZero() {
				invitationId = response.InvitationId
			}
		}

		// Update event responses
		if event.SignUpResponses == nil {
			event.SignUpResponses = make(map[string]*models.SignUpResponse)
		}
		event.SignUpResponses[userIdString] = &response
	}

	// The operator's own availability (auto-filled from Mensa) is submitted under
	// the poll's host name; don't notify them about their own response.
	isOwnerResponse := utils.Coalesce(payload.Guest) &&
		event.OwnerName != nil &&
		payload.Name == strings.TrimSpace(*event.OwnerName)

	// Notify the operator that someone responded (if enabled). Modified by Jack
	// de Haan, 2026: routed through SMTP instead of Listmonk, and falls back to
	// OPERATOR_EMAIL for Mensa-created events that have no owner user.
	if (utils.Coalesce(event.NotificationsEnabled) || event.Type == models.GROUP) && !userHasResponded && userIdString != event.OwnerId.Hex() && !isOwnerResponse {
		// Send email asynchronously
		go func() {
			// Recover from panics
			defer func() {
				if err := recover(); err != nil {
					logger.StdErr.Println(err)
				}
			}()

			// Recipient: the event owner, or the operator for owner-less events.
			// Owner name: prefer the host name set on the poll.
			creator := db.GetUserById(event.OwnerId.Hex())
			recipient := emailsvc.OperatorEmail()
			ownerName := ""
			if event.OwnerName != nil {
				ownerName = strings.TrimSpace(*event.OwnerName)
			}
			if creator != nil {
				recipient = creator.Email
				if ownerName == "" {
					ownerName = creator.FirstName
				}
			}
			if recipient == "" {
				return
			}

			var respondentName string
			if utils.Coalesce(payload.Guest) {
				respondentName = payload.Name
			} else if respondent := db.GetUserById(userIdString); respondent != nil {
				respondentName = fmt.Sprintf("%s %s", respondent.FirstName, respondent.LastName)
			} else {
				respondentName = "Someone"
			}

			// Operator-facing link → the tailnet admin UI (view all responses +
			// schedule), not the public poll page.
			eventUrl := fmt.Sprintf("%s/e/%s", utils.GetAdminBaseUrl(), event.GetId())
			subject := fmt.Sprintf("%s responded to \"%s\"", respondentName, event.Name)
			body := emailsvc.SimpleBody(
				ownerName,
				fmt.Sprintf("<b>%s</b> just added their availability to <b>%s</b>.", respondentName, event.Name),
				eventUrl,
				"View responses",
			)
			emailsvc.Send(utils.Coalesce(event.SenderName), recipient, subject, body)
		}()
	}

	// Send email after X responses (not counting the operator's own auto-fill)
	sendEmailAfterXResponses := utils.Coalesce(event.SendEmailAfterXResponses)
	if sendEmailAfterXResponses > 0 && !userHasResponded && !isOwnerResponse && sendEmailAfterXResponses == len(eventResponses)+1 { // We add 1 because eventResponses is the old event responses before the current user is added
		// Set SendEmailAfterXResponses variable to -1 to prevent additional emails from being sent
		*event.SendEmailAfterXResponses = -1

		// Send email asynchronously
		go func() {
			// Recover from panics
			defer func() {
				if err := recover(); err != nil {
					logger.StdErr.Println(err)
				}
			}()

			// Recipient: the event owner, or the operator for owner-less events.
			// Owner name: prefer the host name set on the poll.
			creator := db.GetUserById(event.OwnerId.Hex())
			recipient := emailsvc.OperatorEmail()
			ownerName := ""
			if event.OwnerName != nil {
				ownerName = strings.TrimSpace(*event.OwnerName)
			}
			if creator != nil {
				recipient = creator.Email
				if ownerName == "" {
					ownerName = creator.FirstName
				}
			}
			if recipient == "" {
				return
			}

			numResponses := len(eventResponses) + 1 // eventResponses is the pre-add snapshot
			// Operator-facing link → the tailnet admin UI, not the public page.
			eventUrl := fmt.Sprintf("%s/e/%s", utils.GetAdminBaseUrl(), event.GetId())
			subject := fmt.Sprintf("\"%s\" reached %d responses", event.Name, numResponses)
			body := emailsvc.SimpleBody(
				ownerName,
				fmt.Sprintf("<b>%s</b> now has <b>%d</b> responses — enough to pick a time.", event.Name, numResponses),
				eventUrl,
				"View responses",
			)
			emailsvc.Send(utils.Coalesce(event.SenderName), recipient, subject, body)
		}()
	}

	// Update event in mongodb
	_, err := db.EventsCollection.UpdateByID(
		context.Background(),
		event.Id,
		bson.M{"$set": eventWithoutWaitingVisibility(event)},
	)
	if err != nil {
		logger.StdErr.Panicln(err)
	}

	// An explicit invitation identity takes precedence over a contact email.
	if invitationId.IsZero() {
		if err := invitations.MarkResponded(c.Request.Context(), event.Id, payload.Email, payload.InviteToken); err != nil {
			logger.StdErr.Printf("invitation response tracking: %v", err)
		}
	}
	if !invitationId.IsZero() {
		_, err := db.InvitationsCollection.UpdateOne(c.Request.Context(), bson.M{"_id": invitationId, "eventId": event.Id, "removed": bson.M{"$ne": true}}, bson.M{"$set": bson.M{"responded": true}})
		if err != nil {
			logger.StdErr.Printf("waiting list response tracking: %v", err)
		}
	}
	c.JSON(http.StatusOK, gin.H{})
}

// @Summary Delete the current user's availability
// @Tags events
// @Accept json
// @Produce json
// @Param eventId path string true "Event ID"
// @Param payload body object{userId=string,guest=bool,name=string} true "Object containing info about the event response to delete"
// @Success 200
// @Router /events/{eventId}/response [delete]
func deleteEventResponse(c *gin.Context, admin bool) {
	payload := struct {
		UserId   string `json:"userId"`
		Guest    *bool  `json:"guest" binding:"required"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}{}
	if err := c.Bind(&payload); err != nil {
		return
	}
	session := sessions.Default(c)
	eventId := c.Param("eventId")
	event := db.GetEventByEitherId(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}
	eventResponses := db.GetEventResponses(event.Id.Hex())

	if *payload.Guest {
		if utils.Coalesce(event.IsArchived) && !admin {
			c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
			return
		}
		hash, exists := guestResponseHash(event, payload.Name)
		if !exists {
			c.JSON(http.StatusNotFound, responses.Error{Error: errsGuestResponseNotFound})
			return
		}
		if !checkGuestPassword(c, hash, payload.Password, admin) {
			return
		}
		if utils.Coalesce(event.IsSignUpForm) {
			delete(event.SignUpResponses, payload.Name)
		} else {
			// Remove response from array
			for i := range eventResponses {
				if eventResponses[i].Response.Name == payload.Name {
					db.EventResponsesCollection.DeleteOne(context.Background(), bson.M{
						"_id": eventResponses[i].Id,
					})
					*event.NumResponses--
					break
				}
			}
		}
	} else {
		userIdInterface := session.Get("userId")
		if userIdInterface == nil {
			c.JSON(http.StatusUnauthorized, responses.Error{Error: errs.NotSignedIn})
			c.Abort()
			return
		}
		userIdString := userIdInterface.(string)

		// Don't allow user to delete availability of other users if they aren't the owner of the event
		if payload.UserId != userIdString && event.OwnerId.Hex() != userIdString {
			c.JSON(http.StatusForbidden, responses.Error{Error: errs.UserNotEventOwner})
			c.Abort()
			return
		}

		if utils.Coalesce(event.IsSignUpForm) {
			delete(event.SignUpResponses, payload.UserId)
		} else {
			// Remove response from array
			for i := range eventResponses {
				if eventResponses[i].UserId == payload.UserId {
					db.EventResponsesCollection.DeleteOne(context.Background(), bson.M{
						"_id": eventResponses[i].Id,
					})
					*event.NumResponses--
					break
				}
			}
		}

		// If this event is a Group, also make the attendee "leave the group" by setting "declined" to true
		if event.Type == models.GROUP {
			user := db.GetUserById(userIdString)
			if user != nil {
				db.AttendeesCollection.UpdateOne(context.Background(), bson.M{
					"email":   user.Email,
					"eventId": event.Id,
				}, bson.M{
					"$set": bson.M{
						"declined": true,
					},
				})
			}
		}
	}

	// Update responses in mongodb
	_, err := db.EventsCollection.UpdateByID(
		context.Background(),
		event.Id,
		bson.M{
			"$set": eventWithoutWaitingVisibility(event),
		},
	)
	if err != nil {
		logger.StdErr.Panicln(err)
	}

	c.JSON(http.StatusOK, gin.H{})
}

// @Summary Rename a guest response
// @Tags events
// @Accept json
// @Produce json
// @Param eventId path string true "Event ID"
// @Param payload body object{oldName=string,newName=string} true "Object containing info about the guest response to rename"
// @Success 200
// @Failure 400 {object} responses.Error "Guest name already exists"
// @Router /events/{eventId}/rename-user [post]
func renameUser(c *gin.Context, admin bool) {
	payload := struct {
		OldName  string `json:"oldName"`
		NewName  string `json:"newName"`
		Password string `json:"password"`
	}{}
	if err := c.Bind(&payload); err != nil {
		return
	}
	eventId := c.Param("eventId")
	event := db.GetEventByEitherId(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}

	if utils.Coalesce(event.IsArchived) && !admin {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}
	if !validGuestName(c, payload.NewName) {
		return
	}
	hash, exists := guestResponseHash(event, payload.OldName)
	if !exists {
		c.JSON(http.StatusNotFound, responses.Error{Error: errsGuestResponseNotFound})
		return
	}
	if !checkGuestPassword(c, hash, payload.Password, admin) {
		return
	}

	// Check if the new name already exists (only if it's different from the old name)
	if payload.NewName != payload.OldName {
		_, response := findResponse(db.GetEventResponses(event.Id.Hex()), payload.NewName)
		if response != nil || event.SignUpResponses[payload.NewName] != nil {
			c.JSON(http.StatusBadRequest, responses.Error{Error: "A guest with this name already exists for this event"})
			return
		}
	}

	// Check if old name is a guest response
	if utils.Coalesce(event.IsSignUpForm) {
		response := event.SignUpResponses[payload.OldName]
		response.Name = payload.NewName
		event.SignUpResponses[payload.NewName] = response
		delete(event.SignUpResponses, payload.OldName)
		if _, err := db.EventsCollection.UpdateByID(context.Background(), event.Id, bson.M{"$set": bson.M{"signUpResponses": event.SignUpResponses}}); err != nil {
			c.JSON(http.StatusInternalServerError, responses.Error{Error: "Could not rename the response."})
			return
		}
	} else if err := db.UpdateGuestResponseName(event.Id.Hex(), payload.OldName, payload.NewName); err != nil {
		c.JSON(http.StatusConflict, responses.Error{Error: "Could not rename the response. The name may already be taken."})
		return
	}

	c.JSON(http.StatusOK, gin.H{})
}

// @Summary Mark the user as having responded to this event
// @Tags events
// @Accept json
// @Produce json
// @Param eventId path string true "Event ID"
// @Param payload body object{email=string} true "Object containing the user's email"
// @Success 200
// @Router /events/{eventId}/responded [post]
func userResponded(c *gin.Context) {
	payload := struct {
		Email string `json:"email" binding:"required"`
	}{}
	if err := c.Bind(&payload); err != nil {
		return
	}

	// Fetch event
	eventId := c.Param("eventId")
	event := db.GetEventByEitherId(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}

	// Update responded boolean for the given email
	if event.Remindees == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.RemindeeEmailNotFound})
		return
	}
	index := utils.Find(*event.Remindees, func(r models.Remindee) bool {
		return r.Email == payload.Email
	})
	if index == -1 {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.RemindeeEmailNotFound})
		return
	}
	if *(*event.Remindees)[index].Responded {
		// If remindee has already responded, just return and don't update db
		c.JSON(http.StatusOK, gin.H{})
		return
	}
	(*event.Remindees)[index].Responded = utils.TruePtr()

	// Delete the reminder email tasks
	for _, taskId := range (*event.Remindees)[index].TaskIds {
		gcloud.DeleteEmailTask(taskId)
	}

	// Update event in database
	db.EventsCollection.UpdateByID(context.Background(), event.Id, bson.M{
		"$set": eventWithoutWaitingVisibility(event),
	})

	// Email owner of event if all remindees have responded
	everyoneResponded := true
	for _, remindee := range *event.Remindees {
		if !*remindee.Responded {
			everyoneResponded = false
			break
		}
	}
	if everyoneResponded {
		// Get owner
		owner := db.GetUserById(event.OwnerId.Hex())

		// Get event url
		baseUrl := utils.GetBaseUrl()
		eventUrl := fmt.Sprintf("%s/e/%s", baseUrl, eventId)

		// Send email
		everyoneRespondedEmailTemplateId := 8
		listmonk.SendEmail(owner.Email, everyoneRespondedEmailTemplateId, bson.M{
			"eventName": event.Name,
			"eventUrl":  eventUrl,
		})
	}

	c.JSON(http.StatusOK, gin.H{})
}

// @Summary Decline the current user's invite to the event
// @Tags events
// @Accept json
// @Produce json
// @Param eventId path string true "Event ID"
// @Success 200
// @Router /events/{eventId}/decline [post]
func declineInvite(c *gin.Context) {
	// Fetch event
	eventId := c.Param("eventId")
	event := db.GetEventById(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}

	// Ensure that event is a group
	if event.Type != models.GROUP {
		c.JSON(http.StatusBadRequest, responses.Error{Error: errs.EventNotGroup})
		return
	}

	// Get current user
	userInterface, _ := c.Get("authUser")
	user := userInterface.(*models.User)

	// Check if user is in attendees array
	attendee := db.AttendeesCollection.FindOne(context.Background(), bson.M{
		"email":   user.Email,
		"eventId": event.Id,
	})
	if attendee == nil {
		// User not in attendees array
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.AttendeeEmailNotFound})
		return
	}

	// Decline invite
	db.AttendeesCollection.UpdateOne(context.Background(), bson.M{
		"email":   user.Email,
		"eventId": event.Id,
	}, bson.M{
		"$set": bson.M{
			"declined": true,
		},
	})

	c.JSON(http.StatusOK, gin.H{})
}

// @Summary Return a map mapping user id to their calendar events that they have enabled for the given time range
// @Tags events
// @Accept json
// @Produce json
// @Param eventId path string true "Event ID"
// @Param timeMin query string true "Lower bound for event's start time to filter by"
// @Param timeMax query string true "Upper bound for event's end time to filter by"
// @Success 200 {object} map[string]map[string]calendar.CalendarEventsWithError
// @Router /events/{eventId}/calendar-availabilities [get]
func getCalendarAvailabilities(c *gin.Context) {
	// Bind query parameters
	payload := struct {
		TimeMin time.Time `form:"timeMin" binding:"required"`
		TimeMax time.Time `form:"timeMax" binding:"required"`
	}{}
	if err := c.Bind(&payload); err != nil {
		return
	}

	// Fetch event
	eventId := c.Param("eventId")
	event := db.GetEventById(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}

	// Ensure that event is a group
	if event.Type != models.GROUP {
		c.JSON(http.StatusBadRequest, responses.Error{Error: errs.EventNotGroup})
		return
	}

	// Get calendar events for each response that has calendar availability enabled
	numCalendarEventsRequests := 0
	calendarEventsChan := make(chan struct {
		UserId string
		Events map[string]calendar.CalendarEventsWithError
	})

	eventResponses := db.GetEventResponses(event.Id.Hex())
	for _, eventResponse := range eventResponses {
		if utils.Coalesce(eventResponse.Response.UseCalendarAvailability) {
			user := db.GetUserById(eventResponse.UserId)
			if user != nil {
				numCalendarEventsRequests++

				// Construct enabled accounts set
				enabledAccounts := make([]string, 0)
				for calendarAccountKey := range utils.Coalesce(eventResponse.Response.EnabledCalendars) {
					enabledAccounts = append(enabledAccounts, calendarAccountKey)
				}

				// Fetch calendar events
				go func(userId string) {
					// Recover from panics
					defer func() {
						if err := recover(); err != nil {
							logger.StdErr.Println(err)
						}
					}()

					calendarEvents, _ := calendar.GetUsersCalendarEvents(user, utils.ArrayToSet(enabledAccounts), payload.TimeMin, payload.TimeMax)
					calendarEventsChan <- struct {
						UserId string
						Events map[string]calendar.CalendarEventsWithError
					}{
						UserId: userId,
						Events: calendarEvents,
					}
				}(eventResponse.UserId)
			}
		}
	}

	// Create a map mapping user id to the calendar events of that user
	userIdToCalendarEvents := make(map[string][]models.CalendarEvent)
	for i := 0; i < numCalendarEventsRequests; i++ {
		calendarEvents := <-calendarEventsChan
		userIdToCalendarEvents[calendarEvents.UserId] = make([]models.CalendarEvent, 0)
		for _, events := range calendarEvents.Events {
			userIdToCalendarEvents[calendarEvents.UserId] = append(userIdToCalendarEvents[calendarEvents.UserId], events.CalendarEvents...)
		}
	}

	// Filter and format calendar events
	authUser := utils.GetAuthUser(c)
	for userId, calendarEvents := range userIdToCalendarEvents {
		// Find the corresponding response
		_, eventResponse := findResponse(eventResponses, userId)
		if eventResponse == nil {
			continue
		}

		// Construct enabled calendar ids set
		enabledCalendarIdsArr := make([]string, 0)
		for _, calendarIds := range utils.Coalesce(eventResponse.EnabledCalendars) {
			enabledCalendarIdsArr = append(enabledCalendarIdsArr, calendarIds...)
		}
		enabledCalendarIds := utils.ArrayToSet(enabledCalendarIdsArr)

		// Update calendar events
		updatedCalendarEvents := make([]models.CalendarEvent, 0)
		for _, calendarEvent := range calendarEvents {
			// Get rid of events on sub calendars that aren't enabled
			if _, ok := enabledCalendarIds[calendarEvent.CalendarId]; !ok {
				continue
			}

			// Redact event names of other users
			if authUser.Id.Hex() != userId {
				calendarEvent.Summary = "BUSY"
			}

			updatedCalendarEvents = append(updatedCalendarEvents, calendarEvent)
		}
		userIdToCalendarEvents[userId] = updatedCalendarEvents
	}

	c.JSON(http.StatusOK, userIdToCalendarEvents)
}

// @Summary Deletes an event based on its id
// @Tags events
// @Produce json
// @Param eventId path string true "Event ID"
// @Success 200
// @Router /events/{eventId} [delete]
func deleteEvent(c *gin.Context) {
	eventId := c.Param("eventId")

	objectId, err := primitive.ObjectIDFromHex(eventId)
	if err != nil {
		// eventId is malformatted
		c.Status(http.StatusBadRequest)
		return
	}

	userInterface, _ := c.Get("authUser")
	user := userInterface.(*models.User)

	// Check if the current user responded
	eventResponses := db.GetEventResponses(eventId)
	hasCurrentUserResponded := false
	for _, resp := range eventResponses {
		if resp.UserId == user.Id.Hex() {
			hasCurrentUserResponded = true
			break
		}
	}
	hasResponses := len(eventResponses) > 0
	if hasCurrentUserResponded {
		// Only set hasResponses to true if there are responses other than the current user's
		hasResponses = len(eventResponses) > 1
	}

	var event models.Event

	if hasResponses {
		// If event has responses, just set isDeleted flag
		result := db.EventsCollection.FindOneAndUpdate(context.Background(), bson.M{
			"_id":     objectId,
			"ownerId": user.Id,
		}, bson.M{
			"$set": bson.M{
				"isDeleted": true,
			},
		})
		err = result.Decode(&event)
		if err != nil {
			logger.StdErr.Panicln(err)
		}
	} else {
		// If event has no responses, actually delete the event object
		result := db.EventsCollection.FindOneAndDelete(context.Background(), bson.M{
			"_id":     objectId,
			"ownerId": user.Id,
		})
		err = result.Decode(&event)
		if err != nil {
			logger.StdErr.Panicln(err)
		}
	}

	// Delete gcloud tasks
	if event.Remindees != nil {
		for _, remindee := range *event.Remindees {
			// Delete email tasks
			for _, taskId := range remindee.TaskIds {
				gcloud.DeleteEmailTask(taskId)
			}
		}
	}

	c.Status(http.StatusOK)
}

// @Summary Duplicate event
// @Tags events
// @Produce json
// @Param eventId path string true "Event ID"
// @Param payload body object{eventName=string,copyAvailability=bool} true "Object containing options for the duplicated event"
// @Success 200
// @Router /events/{eventId}/duplicate [post]
func duplicateEvent(c *gin.Context) {
	payload := struct {
		EventName        string `json:"eventName" binding:"required"`
		CopyAvailability *bool  `json:"copyAvailability" binding:"required"`
	}{}
	if err := c.Bind(&payload); err != nil {
		return
	}

	eventId := c.Param("eventId")
	userInterface, _ := c.Get("authUser")
	user := userInterface.(*models.User)

	// Get event
	event := db.GetEventByEitherId(eventId)
	if event == nil {
		c.Status(http.StatusBadRequest)
		return
	}

	// Make sure user has permission to duplicate this event
	if event.OwnerId != user.Id {
		c.Status(http.StatusForbidden)
		return
	}

	// Update event
	event.Id = primitive.NewObjectID()
	event.Name = payload.EventName
	numResponses := 0
	event.NumResponses = &numResponses
	if *payload.CopyAvailability {
		eventResponses := db.GetEventResponses(eventId)
		for _, eventResponse := range eventResponses {
			eventResponse.Id = primitive.NewObjectID()
			eventResponse.EventId = event.Id
			_, err := db.EventResponsesCollection.InsertOne(context.Background(), eventResponse)
			if err != nil {
				logger.StdErr.Panicln(err)
			}
			*event.NumResponses++
		}
	}

	// Generate short id
	shortId := db.GenerateShortEventId(event.Id)
	event.ShortId = &shortId

	// Insert new event
	result, err := db.EventsCollection.InsertOne(context.Background(), event)
	if err != nil {
		logger.StdErr.Panicln(err)
	}

	insertedId := result.InsertedID.(primitive.ObjectID).Hex()
	c.JSON(http.StatusCreated, gin.H{"eventId": insertedId, "shortId": shortId})
}

// @Summary Archive an event
// @Tags events
// @Accept json
// @Produce json
// @Param eventId path string true "Event ID"
// @Param payload body object{archive=bool} true "Archive status"
// @Success 200
// @Router /events/{eventId}/archive [post]
func archiveEvent(c *gin.Context) {
	payload := struct {
		Archive *bool `json:"archive" binding:"required"`
	}{}
	if err := c.Bind(&payload); err != nil {
		c.Status(http.StatusBadRequest)
		return
	}

	eventId := c.Param("eventId")

	objectId, err := primitive.ObjectIDFromHex(eventId)
	if err != nil {
		// eventId is malformatted
		c.Status(http.StatusBadRequest)
		return
	}

	userInterface, _ := c.Get("authUser")
	user := userInterface.(*models.User)

	result := db.EventsCollection.FindOneAndUpdate(context.Background(), bson.M{
		"_id":     objectId,
		"ownerId": user.Id,
	}, bson.M{
		"$set": bson.M{
			"isArchived": payload.Archive,
		},
	})
	var event models.Event
	err = result.Decode(&event)
	if err != nil {
		logger.StdErr.Panicln(err)
	}

	c.Status(http.StatusOK)
}

// Helper function to find a response by userId
func findResponse(responses []models.EventResponse, userId string) (int, *models.Response) {
	for i, resp := range responses {
		if resp.UserId == userId {
			return i, resp.Response
		}
	}
	return -1, nil
}

// Helper function to get all responses as a map (for backward compatibility)
func getResponsesMap(responses []models.EventResponse) map[string]*models.Response {
	result := make(map[string]*models.Response)
	for _, resp := range responses {
		resp.Response.PasswordProtected = resp.Response.PasswordHash != ""
		result[resp.UserId] = resp.Response
	}
	return result
}

// Added by Jack de Haan, 2026 (meet fork of Timeful). See NOTICE.
// slugify normalises a user-provided custom slug: lowercase, runs of anything
// that isn't [a-z0-9] collapse to a single hyphen, trimmed of leading/trailing
// hyphens, capped at 64 chars. Returns "" when nothing usable remains.
func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastHyphen := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastHyphen = false
		} else if b.Len() > 0 && !lastHyphen {
			b.WriteRune('-')
			lastHyphen = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > 64 {
		slug = strings.Trim(slug[:64], "-")
	}
	return slug
}

// Added by Jack de Haan, 2026 (meet fork of Timeful). See NOTICE.
// listOperatorEvents returns every active (non-deleted) event the operator
// created from Mensa — those have no owner user (ownerId is the nil id). It is
// registered only on the admin listener, which is reachable solely over the
// tailnet, so it needs no session. Each item carries live response counts,
// respondent names, invitee (remindee) status, and the notification settings so
// the Meet book can list and manage polls.
func listOperatorEvents(c *gin.Context) {
	// Operator (Mensa-created) events have no owner. Because OwnerId is stored
	// with `omitempty`, a nil owner is omitted from the document entirely, so we
	// match both "ownerId is the nil id" and "ownerId field is absent".
	cursor, err := db.EventsCollection.Find(
		context.Background(),
		bson.M{
			"$and": bson.A{
				bson.M{"$or": bson.A{
					bson.M{"ownerId": primitive.NilObjectID},
					bson.M{"ownerId": bson.M{"$exists": false}},
				}},
				bson.M{"$or": bson.A{
					bson.M{"isDeleted": bson.M{"$exists": false}},
					bson.M{"isDeleted": false},
				}},
			},
		},
		options.Find().SetSort(bson.M{"_id": -1}),
	)
	if err != nil {
		logger.StdErr.Panicln(err)
	}
	events := make([]models.Event, 0)
	if err := cursor.All(context.Background(), &events); err != nil {
		logger.StdErr.Panicln(err)
	}

	type respondent struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	type item struct {
		EventId                  string               `json:"eventId"`
		ShortId                  string               `json:"shortId"`
		Name                     string               `json:"name"`
		Dates                    []primitive.DateTime `json:"dates"`
		NumResponses             int                  `json:"numResponses"`
		Respondents              []respondent         `json:"respondents"`
		Remindees                []models.Remindee    `json:"remindees"`
		NotificationsEnabled     bool                 `json:"notificationsEnabled"`
		CollectEmails            bool                 `json:"collectEmails"`
		BlindAvailabilityEnabled bool                 `json:"blindAvailabilityEnabled"`
		Archived                 bool                 `json:"archived"`
	}

	out := make([]item, 0, len(events))
	for _, e := range events {
		eventResponses := db.GetEventResponses(e.Id.Hex())
		respondents := make([]respondent, 0, len(eventResponses))
		for _, r := range eventResponses {
			if r.Response != nil {
				respondents = append(respondents, respondent{Name: r.Response.Name, Email: r.Response.Email})
			}
		}
		remindees := make([]models.Remindee, 0)
		if e.Remindees != nil {
			remindees = *e.Remindees
		}
		if inviteList, err := invitations.List(c.Request.Context(), &e); err == nil {
			remindees = make([]models.Remindee, 0, len(inviteList))
			for _, inv := range inviteList {
				responded := inv.Responded
				remindees = append(remindees, models.Remindee{Email: inv.Email, Responded: &responded})
			}
		} else {
			c.JSON(500, gin.H{"error": "Could not load invitee status."})
			return
		}
		out = append(out, item{
			EventId:                  e.Id.Hex(),
			ShortId:                  e.GetId(),
			Name:                     e.Name,
			Dates:                    e.Dates,
			NumResponses:             len(eventResponses),
			Respondents:              respondents,
			Remindees:                remindees,
			NotificationsEnabled:     utils.Coalesce(e.NotificationsEnabled),
			CollectEmails:            utils.Coalesce(e.CollectEmails),
			BlindAvailabilityEnabled: utils.Coalesce(e.BlindAvailabilityEnabled),
			Archived:                 utils.Coalesce(e.IsArchived),
		})
	}

	c.JSON(http.StatusOK, out)
}

// deleteOperatorEvent deletes an operator (owner-less) event and its responses.
// Auth-free on the tailnet-only admin listener; it refuses to touch any event
// that has a real owner as a safety guard.
func deleteOperatorEvent(c *gin.Context) {
	eventId := c.Param("eventId")
	event := db.GetEventByEitherId(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}
	if event.OwnerId != primitive.NilObjectID {
		c.JSON(http.StatusForbidden, responses.Error{Error: errs.UserNotEventOwner})
		return
	}

	db.EventResponsesCollection.DeleteMany(context.Background(), bson.M{"eventId": event.Id})
	if _, err := db.EventsCollection.DeleteOne(context.Background(), bson.M{"_id": event.Id}); err != nil {
		logger.StdErr.Panicln(err)
	}

	c.Status(http.StatusOK)
}

// archiveOperatorEvent archives an operator (owner-less) poll: it hides the poll
// from the public listener (its public link 404s) while keeping it live on the
// admin/tailnet listener, and renames its slug to "<slug>_archiveN" so the
// original slug is freed for a new poll. Auth-free on the tailnet-only admin
// listener. Added by Jack de Haan, 2026 (meet fork of Timeful). See NOTICE.
func archiveOperatorEvent(c *gin.Context) {
	eventId := c.Param("eventId")
	event := db.GetEventByEitherId(eventId)
	if event == nil {
		c.JSON(http.StatusNotFound, responses.Error{Error: errs.EventNotFound})
		return
	}
	if event.OwnerId != primitive.NilObjectID {
		c.JSON(http.StatusForbidden, responses.Error{Error: errs.UserNotEventOwner})
		return
	}

	newSlug := freeArchiveSlug(event.GetId())
	if _, err := db.EventsCollection.UpdateByID(context.Background(), event.Id, bson.M{
		"$set": bson.M{
			"isArchived": true,
			"shortId":    newSlug,
		},
	}); err != nil {
		logger.StdErr.Panicln(err)
	}

	c.JSON(http.StatusOK, gin.H{"shortId": newSlug})
}

// freeArchiveSlug returns the first available "<base>_archiveN" slug (N from 1).
func freeArchiveSlug(base string) string {
	for n := 1; ; n++ {
		candidate := fmt.Sprintf("%s_archive%d", base, n)
		if db.GetEventByShortId(candidate) == nil {
			return candidate
		}
	}
}

// Full event snapshots must not undo concurrent admin access settings.
// These settings are written only by their dedicated admin endpoints.
func eventWithoutWaitingVisibility(event *models.Event) models.Event {
	snapshot := *event
	snapshot.ShowWaitingFor = nil
	snapshot.AllowAnonymousEditing = nil
	return snapshot
}
