// Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
package routes

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/time/rate"
	"schej.it/server/db"
	"schej.it/server/models"
	"schej.it/server/responses"
	"schej.it/server/utils"
)

type guestPasswordLimit struct {
	limiter *rate.Limiter
	seen    time.Time
}

var guestPasswordLimits = struct {
	sync.Mutex
	entries map[string]*guestPasswordLimit
}{entries: make(map[string]*guestPasswordLimit)}

// Bound both guessing attempts and bcrypt work, including direct API requests.
// Idle entries expire and the map is capped so arbitrary poll IDs cannot grow it.
func allowGuestPasswordAttempt(c *gin.Context) bool {
	// Use the peer address rather than trusting caller-supplied forwarding
	// headers. Traffic from a shared proxy shares a per-poll attempt budget.
	key := c.RemoteIP() + "\x00" + c.Param("eventId")
	now := time.Now()
	guestPasswordLimits.Lock()
	defer guestPasswordLimits.Unlock()
	entry := guestPasswordLimits.entries[key]
	if entry == nil {
		for key, entry := range guestPasswordLimits.entries {
			if now.Sub(entry.seen) > 10*time.Minute {
				delete(guestPasswordLimits.entries, key)
			}
		}
		if len(guestPasswordLimits.entries) >= 4096 {
			return false
		}
		entry = &guestPasswordLimit{limiter: rate.NewLimiter(rate.Every(2*time.Second), 30)}
		guestPasswordLimits.entries[key] = entry
	}
	entry.seen = now
	return entry.limiter.AllowN(now, 1)
}

func validGuestName(c *gin.Context, name string) bool {
	if strings.TrimSpace(name) == "" || len(name) > 100 || primitive.IsValidObjectID(name) {
		c.JSON(http.StatusBadRequest, responses.Error{Error: "Please use a name between 1 and 100 bytes, rather than an account ID."})
		return false
	}
	return true
}

// A missing hash deliberately means admin-only editing, including old responses.
// The admin flag comes from listener registration, never from request JSON.
func checkGuestPassword(c *gin.Context, hash, password string, admin bool) bool {
	if admin {
		return true
	}
	if hash == "" {
		c.JSON(http.StatusForbidden, responses.Error{Error: "Only the admin can change this response because no edit password was set."})
		return false
	}
	if c.Request != nil && !allowGuestPasswordAttempt(c) {
		c.Header("Retry-After", "30")
		c.JSON(http.StatusTooManyRequests, responses.Error{Error: "Too many password attempts. Wait a moment and try again."})
		return false
	}
	if len(password) > 72 || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		c.JSON(http.StatusForbidden, responses.Error{Error: "Incorrect edit password."})
		return false
	}
	return true
}

func newGuestPassword(c *gin.Context, password string) (string, bool) {
	if password == "" {
		return "", true
	}
	if len(password) > 72 {
		c.JSON(http.StatusBadRequest, responses.Error{Error: "The edit password is too long. Please use a shorter password."})
		return "", false
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, responses.Error{Error: "Could not save the edit password."})
		return "", false
	}
	return string(hash), true
}

func guestResponseHash(event *models.Event, name string) (string, bool) {
	if utils.Coalesce(event.IsSignUpForm) {
		r := event.SignUpResponses[name]
		if r != nil && r.Name != "" {
			return r.PasswordHash, true
		}
		return "", false
	}
	_, r := findResponse(db.GetEventResponses(event.Id.Hex()), name)
	if r == nil || r.Name == "" {
		return "", false
	}
	return r.PasswordHash, true
}

func verifyGuestPassword(c *gin.Context, admin bool) {
	payload := struct {
		Name     string `json:"name" binding:"required"`
		Password string `json:"password"`
	}{}
	if c.ShouldBindJSON(&payload) != nil {
		c.JSON(http.StatusBadRequest, responses.Error{Error: "A guest name is required."})
		return
	}
	event := db.GetEventByEitherId(c.Param("eventId"))
	if event == nil || (utils.Coalesce(event.IsArchived) && !admin) {
		c.JSON(http.StatusNotFound, responses.Error{Error: errsGuestResponseNotFound})
		return
	}
	hash, exists := guestResponseHash(event, payload.Name)
	if !exists {
		c.JSON(http.StatusNotFound, responses.Error{Error: errsGuestResponseNotFound})
		return
	}
	if checkGuestPassword(c, hash, payload.Password, admin || utils.Coalesce(event.AllowAnonymousEditing)) {
		c.Status(http.StatusNoContent)
	}
}

const errsGuestResponseNotFound = "Guest response not found."
