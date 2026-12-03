package common_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"nebius.ai/slurm-operator/internal/render/common"
)

func TestWithExtra(t *testing.T) {
	t.Run("doesn't override base keys and doesn't modify the inputs", func(t *testing.T) {
		base := map[string]string{"owned": "operator"}
		extra := map[string]string{"owned": "user", "extra": "user"}

		got := common.WithExtra(base, extra)

		assert.Equal(t, map[string]string{"owned": "operator", "extra": "user"}, got)
		assert.Equal(t, map[string]string{"owned": "operator"}, base)
		assert.Equal(t, map[string]string{"owned": "user", "extra": "user"}, extra)
	})

	t.Run("nil base", func(t *testing.T) {
		assert.Equal(t, map[string]string{"extra": "user"}, common.WithExtra(nil, map[string]string{"extra": "user"}))
	})

	t.Run("no extra", func(t *testing.T) {
		assert.Nil(t, common.WithExtra(nil, nil))
		assert.Equal(t, map[string]string{"a": "b"}, common.WithExtra(map[string]string{"a": "b"}, nil))
	})
}
