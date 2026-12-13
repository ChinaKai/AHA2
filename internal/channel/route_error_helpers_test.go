package channel

import "github.com/ChinaKai/AHA2/internal/store"

func isRouteError(err error, code string) bool {
	routeErr, ok := store.IsChannelRouteError(err)
	return ok && routeErr.Code == code
}
