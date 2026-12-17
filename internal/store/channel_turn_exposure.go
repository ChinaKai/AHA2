package store

import (
	"context"
	"strings"
)

// TaskChannelHosted reports whether the Task is owned by a channel host: it
// lives in a channel host Project, or it is the host Task of a conversation
// (conversation_host). Such a Task answers an external conversation on behalf of
// the channel, so the knowledge and workspace domain MCPs stay closed for every
// Turn it runs, including one the owner starts from the Web. An ordinary Task
// that is only bound to a group or private chat (task_route) is not hosted.
// Unlike IsManagedChannelTask this returns the store error, so a gate can fail
// closed.
func (s *Store) TaskChannelHosted(ctx context.Context, taskID, projectID string) (bool, error) {
	var hosted bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM projects WHERE id=?2 AND ?2<>'' AND project_type='channel')
		    OR EXISTS(SELECT 1 FROM channel_instances WHERE host_project_id=?2 AND ?2<>'')
		    OR EXISTS(SELECT 1 FROM channel_conversations WHERE host_task_id=?1 AND ?1<>'')
		    OR EXISTS(SELECT 1 FROM channel_subscriptions WHERE source_task_id=?1 AND ?1<>'' AND kind='conversation_host')`,
		strings.TrimSpace(taskID), strings.TrimSpace(projectID)).Scan(&hosted)
	return hosted, err
}
