//go:build !linux

package payloadfetch

import (
	"context"
	"errors"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
)

var ErrFetch = errors.New("payload store fetch requires the Linux payload helper")

func Fetch(context.Context, payloadstore.Manager, []payloadstore.File) (payloadstore.Result, error) {
	return payloadstore.Result{}, ErrFetch
}
