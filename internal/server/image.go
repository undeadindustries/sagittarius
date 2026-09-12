package server

import (
	"encoding/base64"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
)

func decodeImage(b protocol.ContentBlock, maxBytes int) ([]byte, error) {
	if err := promptimg.ValidateCap(b.MIMEType, estimatedDecodedLen(b.Data), maxBytes); err != nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeInvalidImage, Message: err.Error()}
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b.Data))
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeInvalidImage, Message: "invalid base64 image data"}
	}
	if err := promptimg.ValidateCap(b.MIMEType, len(data), maxBytes); err != nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeInvalidImage, Message: err.Error()}
	}
	return data, nil
}

func estimatedDecodedLen(b64 string) int {
	n := len(strings.TrimSpace(b64))
	return n * 3 / 4
}
