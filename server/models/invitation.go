// Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
package models

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

// Invitations live separately from the event: saving poll settings must not
// replace delivery status or resurrect reminders for someone who responded.
type Invitation struct {
	Id             primitive.ObjectID `json:"id" bson:"_id,omitempty"`
	EventId        primitive.ObjectID `json:"-" bson:"eventId"`
	Email          string             `json:"email" bson:"email"`
	GreetingName   string             `json:"greetingName" bson:"greetingName"`
	Message        string             `json:"message" bson:"message"`
	Token          string             `json:"-" bson:"token"`
	Responded      bool               `json:"responded" bson:"responded"`
	Removed        bool               `json:"-" bson:"removed"`
	Status         string             `json:"status" bson:"status"`
	Kind           string             `json:"kind" bson:"kind"`
	PendingMessage string             `json:"-" bson:"pendingMessage"`
	QueuedAt       time.Time          `json:"queuedAt" bson:"queuedAt"`
	LeaseUntil     time.Time          `json:"-" bson:"leaseUntil"`
	LastSentAt     *time.Time         `json:"lastSentAt" bson:"lastSentAt,omitempty"`
	Error          string             `json:"error" bson:"error"`
}
