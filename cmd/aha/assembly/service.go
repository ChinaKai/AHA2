// Package assembly connects the control plane's application service to
// provider implementations that must stay outside internal.
package assembly

import (
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func NewService(database *store.Store, files *secrets.FileStore, executor app.Executor) *app.Service {
	service := app.NewService(database, files, executor)
	service.SetChannelDocuments(feishuDocuments{})
	return service
}
