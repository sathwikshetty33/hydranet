package deception

import "context"

type DeceptionService interface {
	Start(ctx context.Context) error
	Shutdown(ctx context.Context) error
}
