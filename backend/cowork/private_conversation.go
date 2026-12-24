package cowork

import "net/http"

// A member-only conversation is never implicitly accessible to an administrator.
func (space *Workspace) threadVisibleTo(id, member string) bool {
	if id == "" {
		return true
	}
	thread := namedThread(space, id)
	return thread != nil && (thread.PrivateMemberID == "" || thread.PrivateMemberID == member)
}

func (space *Workspace) privateThreadOwner(id string) string {
	if thread := namedThread(space, id); thread != nil {
		return thread.PrivateMemberID
	}
	return ""
}

func conversationAudience(thread *Thread) string {
	if thread != nil && thread.PrivateMemberID != "" {
		return "private_member"
	}
	return "shared_team"
}

func mayManageSlackBinding(w http.ResponseWriter, space *Workspace, member Account, thread *Thread) bool {
	if thread == nil || !space.threadVisibleTo(thread.ID, member.ID) {
		fail(w, 404, "Conversation not found.")
		return false
	}
	if thread.PrivateMemberID != "" {
		return member.ID != "" && thread.PrivateMemberID == member.ID
	}
	return requireWorkspaceAdmin(w, space, member)
}
