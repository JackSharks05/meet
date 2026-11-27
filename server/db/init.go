// Modified by Jack de Haan, 2026 (meet fork of Timeful). See NOTICE.
// Mongo connection URI + database name are now read from the environment
// (MONGO_URI / MONGO_DB) so the server can run against a containerized Mongo.
package db

import (
	"context"
	"os"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"schej.it/server/logger"
)

var Client *mongo.Client
var Db *mongo.Database
var EventsCollection *mongo.Collection
var UsersCollection *mongo.Collection
var DailyUserLogCollection *mongo.Collection
var FriendRequestsCollection *mongo.Collection
var EventResponsesCollection *mongo.Collection
var AttendeesCollection *mongo.Collection
var InvitationsCollection *mongo.Collection

func Init() func() {
	// Read connection settings from the environment (with sensible local defaults)
	mongoUri := os.Getenv("MONGO_URI")
	if mongoUri == "" {
		mongoUri = "mongodb://localhost"
	}
	dbName := os.Getenv("MONGO_DB")
	if dbName == "" {
		dbName = "schej-it"
	}

	// Establish mongodb connection
	var ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	Client, err := mongo.Connect(ctx, options.Client().ApplyURI(mongoUri))
	if err != nil {
		logger.StdErr.Panicln(err)
	}

	// Define mongodb database + collections
	Db = Client.Database(dbName)
	EventsCollection = Db.Collection("events")
	UsersCollection = Db.Collection("users")
	DailyUserLogCollection = Db.Collection("dailyuserlogs")
	FriendRequestsCollection = Db.Collection("friendrequests")
	EventResponsesCollection = Db.Collection("eventResponses")
	AttendeesCollection = Db.Collection("attendees")
	InvitationsCollection = Db.Collection("eventInvitations")
	_, err = InvitationsCollection.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "eventId", Value: 1}, {Key: "email", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("invitation_identity"),
	})
	if err != nil {
		logger.StdErr.Panicln(err)
	}
	_, err = InvitationsCollection.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "status", Value: 1}, {Key: "queuedAt", Value: 1}},
	})
	if err != nil {
		logger.StdErr.Panicln(err)
	}
	// Modified by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
	// Two simultaneous first submissions must not create duplicate identities
	// with different passwords. Mongo enforces the same identity used by edits.
	_, err = EventResponsesCollection.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "eventId", Value: 1}, {Key: "userId", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("event_response_identity"),
	})
	if err != nil {
		logger.StdErr.Panicln(err)
	}

	// Return a function to close the connection
	return func() {
		Client.Disconnect(ctx)
	}
}

// MongoDB backup / restore commands

// Backup
// mongodump --uri="mongodb://localhost:27017" --db=schej-it

// Restore
// mongorestore --uri="mongodb://localhost:27017" --drop --db=schej-it ./dump
