package gateway

import (
	"context"
	"github.com/emiago/diago"
)

// Compile-time contract checks against the pinned post-v0.40 API. No network is
// opened and no nil dialog method is invoked.
var _ func(*diago.DialogServerSession, diago.AnswerOptions) (*diago.DialogMedia, error) = (*diago.DialogServerSession).Answer
var _ func(*diago.DialogClientSession, context.Context, diago.InviteClientOptions) (*diago.DialogMedia, error) = (*diago.DialogClientSession).Invite
var _ func(*diago.DialogClientSession, context.Context) error = (*diago.DialogClientSession).Ack
var _ func(*diago.DialogMedia) error = (*diago.DialogMedia).Close
