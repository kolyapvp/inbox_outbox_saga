package outbox

import (
	"context"

	pkgoutbox "github.com/kolyapvp/inbox_outbox_saga/pkg/outbox"
)

// Event aliases the reusable pkg/outbox.Event type.
type Event = pkgoutbox.Event

// Repository defines persistence operations used by application use cases.
type Repository interface {
	Create(ctx context.Context, event *Event) error
	FetchBatch(ctx context.Context, limit int) ([]*Event, error)
	MarkProcessed(ctx context.Context, ids []string) error
}
