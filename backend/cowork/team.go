package cowork

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/mail"
	"sort"
	"strings"
	"time"
)

const (
	teamInvitePrefix      = "team_"
	teamInviteLifetime    = 7 * 24 * time.Hour
	invalidTeamInvitation = "That workspace invitation is invalid, expired, or for a different email address."
	teamMember            = "Member"
	teamAdministrator     = "Administrator"
)

type teamInvitation struct {
	Email, Role string
	Expires     time.Time
	InviterID   string     `json:",omitempty"`
	AcceptedAt  *time.Time `json:",omitempty"`
	RevokedAt   *time.Time `json:",omitempty"`
	EmailSent   bool       `json:",omitempty"`
}

type teamInvitationView struct {
	ID, Email, Role, Status, EmailStatus string
	Expires                              time.Time
	AcceptedAt                           *time.Time `json:",omitempty"`
	RevokedAt                            *time.Time `json:",omitempty"`
}

func (space *Workspace) canManage(account Account) bool {
	return space != nil && account.ID != "" && (account.ID == space.Owner ||
		(account.Workspace == space.ID && account.WorkspaceAdmin))
}

func (space *Workspace) memberRole(account Account) string {
	if account.ID == space.Owner {
		return "Owner"
	}
	if space.canManage(account) {
		return teamAdministrator
	}
	return teamMember
}

func requireWorkspaceAdmin(w http.ResponseWriter, space *Workspace, account Account) bool {
	if !adminMFASatisfied(account.SessionMFA) {
		fail(w, http.StatusForbidden, "Verify a second factor in Account security before managing this workspace.")
		return false
	}
	if !space.canManage(account) {
		fail(w, http.StatusForbidden, "Workspace administrator access required.")
		return false
	}
	return true
}

func (invite teamInvitation) status(now time.Time) string {
	switch {
	case invite.AcceptedAt != nil:
		return "Accepted"
	case invite.RevokedAt != nil:
		return "Revoked"
	case !invite.Expires.After(now):
		return "Expired"
	default:
		return "Pending"
	}
}

func joinInvitedWorkspace(d *database, account *Account, code string, now time.Time) (bool, string) {
	code = strings.TrimSpace(code)
	if code == "" || account.Workspace != "" {
		return false, ""
	}
	if strings.HasPrefix(code, teamInvitePrefix) {
		if len(code) != len(teamInvitePrefix)+48 {
			return false, ""
		}
		id := hashToken(code)
		for _, space := range d.Workspaces {
			invite, ok := space.TeamInvitations[id]
			if ok && invite.Email == account.Email && invite.status(now) == "Pending" {
				account.Workspace, account.WorkspaceAdmin = space.ID, invite.Role == teamAdministrator
				invite.AcceptedAt = &now
				space.TeamInvitations[id] = invite
				for _, teammate := range d.Accounts {
					if teammate.ID == invite.InviterID && teammate.Workspace == space.ID {
						return true, teammate.Email
					}
				}
				return true, ""
			}
		}
		return false, ""
	}
	// Previously issued workspace codes continue to grant member access.
	for _, space := range d.Workspaces {
		if space.Invite == code {
			account.Workspace, account.WorkspaceAdmin = space.ID, false
			return true, ""
		}
	}
	return false, ""
}

func setTeamJoinNotification(w http.ResponseWriter, inviter string) {
	if inviter != "" {
		w.Header().Set("X-Cowork-Team-Inviter", base64.RawURLEncoding.EncodeToString([]byte(inviter)))
	}
}

func teamInvitations(space *Workspace, now time.Time) []teamInvitationView {
	invites := []teamInvitationView{}
	for id, invite := range space.TeamInvitations {
		emailStatus := "Link only"
		if invite.InviterID != "" {
			emailStatus = "Unconfirmed"
		}
		if invite.EmailSent {
			emailStatus = "Sent"
		}
		invites = append(invites, teamInvitationView{
			ID: id, Email: invite.Email, Role: invite.Role, Status: invite.status(now), EmailStatus: emailStatus,
			Expires: invite.Expires, AcceptedAt: invite.AcceptedAt, RevokedAt: invite.RevokedAt,
		})
	}
	sort.Slice(invites, func(i, j int) bool {
		if invites[i].Expires.Equal(invites[j].Expires) {
			return invites[i].Email < invites[j].Email
		}
		return invites[i].Expires.After(invites[j].Expires)
	})
	return invites
}

func saveTeamChange(w http.ResponseWriter, d *database) bool {
	if err := save(d); err != nil {
		if errors.Is(err, errStaleWorkspace) {
			fail(w, http.StatusConflict, "The workspace changed. Try again.")
		} else {
			fail(w, http.StatusInternalServerError, "Could not save team changes.")
		}
		return false
	}
	return true
}

func teamAPI(w http.ResponseWriter, r *http.Request, d *database, account Account, space *Workspace, route string) {
	if !requireWorkspaceAdmin(w, space, account) {
		return
	}
	now := time.Now()
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "Use a JSON POST for this team operation.")
		return
	}
	var input struct{ ID, Email, Role, Token string }
	if !decode(w, r, &input) {
		return
	}
	if (route == "team/invite" || route == "team/role") && input.Role != teamMember && input.Role != teamAdministrator {
		fail(w, http.StatusBadRequest, "Choose Member or Administrator.")
		return
	}
	switch route {
	case "team/invite":
		email := strings.ToLower(strings.TrimSpace(input.Email))
		address, err := mail.ParseAddress(email)
		if err != nil || address.Address != email || len(email) > 254 {
			fail(w, http.StatusBadRequest, "Enter a valid email address.")
			return
		}
		if member, exists := d.Accounts[email]; exists {
			if member.Workspace == space.ID {
				fail(w, http.StatusConflict, "This person is already on the team.")
			} else {
				fail(w, http.StatusConflict, "This email already belongs to another Cowork workspace.")
			}
			return
		}
		if space.TeamInvitations == nil {
			space.TeamInvitations = make(map[string]teamInvitation)
		}
		for id, invite := range space.TeamInvitations {
			if invite.Email == email {
				delete(space.TeamInvitations, id)
			}
		}
		token := teamInvitePrefix + key()
		id := hashToken(token)
		space.TeamInvitations[id] = teamInvitation{Email: email, Role: input.Role, Expires: now.Add(teamInviteLifetime), InviterID: account.ID}
		d.trackUser("member_invited", id, space, account, "", "", "web", id, map[string]any{"role": strings.ToLower(input.Role)})
		if saveTeamChange(w, d) {
			jsonReply(w, http.StatusCreated, map[string]any{"id": id, "token": token, "email": email, "inviter": account.Name, "invites": teamInvitations(space, now)})
		}
	case "team/invite/sent":
		id := hashToken(input.Token)
		invite, ok := space.TeamInvitations[id]
		if !ok || invite.InviterID != account.ID {
			fail(w, http.StatusNotFound, "Invitation not found.")
			return
		}
		invite.EmailSent = true
		space.TeamInvitations[id] = invite
		if saveTeamChange(w, d) {
			jsonReply(w, http.StatusOK, map[string]any{"invites": teamInvitations(space, now)})
		}
	case "team/invite/revoke":
		invite, ok := space.TeamInvitations[input.ID]
		if !ok {
			fail(w, http.StatusNotFound, "Invitation not found.")
			return
		}
		if invite.status(now) != "Pending" && invite.RevokedAt == nil {
			fail(w, http.StatusConflict, "Only pending invitations can be revoked.")
			return
		}
		if invite.RevokedAt == nil {
			invite.RevokedAt = &now
			space.TeamInvitations[input.ID] = invite
			if !saveTeamChange(w, d) {
				return
			}
		}
		jsonReply(w, http.StatusOK, map[string]any{"invites": teamInvitations(space, now)})
	case "team/role":
		for email, member := range d.Accounts {
			if member.ID != input.ID || member.Workspace != space.ID {
				continue
			}
			if member.ID == space.Owner || member.ID == account.ID {
				fail(w, http.StatusForbidden, "You can change roles for other teammates. The workspace owner keeps their role.")
				return
			}
			member.WorkspaceAdmin = input.Role == teamAdministrator
			d.Accounts[email] = member
			if saveTeamChange(w, d) {
				view(w, d, account)
			}
			return
		}
		fail(w, http.StatusNotFound, "Teammate not found in this workspace.")
	}
}
