package systembackuptrial

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"clawreef/internal/middleware"
	"github.com/gin-gonic/gin"
)

const trialDownloadCookie = "cm-trial-delivery"
const trialDownloadValidity = time.Minute

type trialDownloadTicket struct {
	id, digest string
	actor      int
	expires    time.Time
}

// A one-use browser download grant avoids materializing the archive in a Blob.
// The ticket travels in a path-scoped cookie and never appears in a URL.
func (s *Service) handleDownloadTicket(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var request struct {
		Digest string `json:"ciphertext_sha256"`
	}
	id := c.Param("id")
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 512))
	decoder.DisallowUnknownFields()
	if !taskID.MatchString(id) || decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF ||
		!ciphertextDigest.MatchString(request.Digest) {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "source" || profile.Source.LiteSiteSnapshotUID == "" {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	user := middleware.GetCurrentUser(c)
	if user == nil || user.ID <= 0 {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	token := newID()
	now := time.Now()
	s.mu.Lock()
	if s.downloadTickets == nil {
		s.downloadTickets = make(map[string]trialDownloadTicket)
	}
	for key, ticket := range s.downloadTickets {
		if !now.Before(ticket.expires) {
			delete(s.downloadTickets, key)
		}
	}
	if len(s.downloadTickets) >= 16 {
		s.mu.Unlock()
		c.AbortWithStatus(http.StatusTooManyRequests)
		return
	}
	s.downloadTickets[token] = trialDownloadTicket{id: id, digest: request.Digest, actor: user.ID, expires: now.Add(trialDownloadValidity)}
	s.mu.Unlock()

	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(trialDownloadCookie, token, int(trialDownloadValidity/time.Second),
		strings.TrimSuffix(c.Request.URL.Path, "/transfer-ticket")+"/delivery", "", c.Request.TLS != nil, true)
	c.Status(http.StatusNoContent)
}

func (s *Service) handleTicketedDownload(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id := c.Param("id")
	token, err := c.Cookie(trialDownloadCookie)
	if err != nil || !taskID.MatchString(id) || !taskID.MatchString(token) || c.Request.URL.RawQuery != "" {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	s.mu.Lock()
	ticket, ok := s.downloadTickets[token]
	if ok && id == ticket.id {
		delete(s.downloadTickets, token)
	}
	s.mu.Unlock()
	if !ok || id != ticket.id || !time.Now().Before(ticket.expires) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	s.auditRequest(c, "download", ticket.actor, func(c *gin.Context) { s.exportDelivery(c, id, ticket.digest) })
}
