package service

import (
	"errors"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/go-redis/redis/v8"
)

const userRelayBlockKeyPrefix = "relay:block:v1:user:"

var ErrRelayBlockStoreUnavailable = errors.New("relay block Redis store unavailable")

// RelayBlock is intentionally scoped to a user today. The key builder keeps the
// storage boundary ready for a future token-level scope without changing callers.
type RelayBlock struct {
	ExpiresAt int64 `json:"expires_at"`
}

func userRelayBlockKey(userID int) string {
	return userRelayBlockKeyPrefix + strconv.Itoa(userID)
}

func SetUserRelayBlock(userID int, expiresAt int64) error {
	if userID <= 0 || expiresAt <= time.Now().Unix() || !common.RedisEnabled || common.RDB == nil {
		return ErrRelayBlockStoreUnavailable
	}
	return common.RedisSet(userRelayBlockKey(userID), strconv.FormatInt(expiresAt, 10), time.Until(time.Unix(expiresAt, 0)))
}

func GetUserRelayBlock(userID int) (*RelayBlock, error) {
	if userID <= 0 || !common.RedisEnabled || common.RDB == nil {
		return nil, ErrRelayBlockStoreUnavailable
	}
	value, err := common.RedisGet(userRelayBlockKey(userID))
	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}
		return nil, err
	}
	expiresAt, err := strconv.ParseInt(value, 10, 64)
	if err != nil || expiresAt <= time.Now().Unix() {
		_ = common.RedisDel(userRelayBlockKey(userID))
		return nil, nil
	}
	return &RelayBlock{ExpiresAt: expiresAt}, nil
}

func ClearUserRelayBlock(userID int) error {
	if userID <= 0 || !common.RedisEnabled || common.RDB == nil {
		return ErrRelayBlockStoreUnavailable
	}
	return common.RedisDel(userRelayBlockKey(userID))
}
