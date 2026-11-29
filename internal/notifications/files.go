package notifications

import (
	"fmt"
	"os"

	"github.com/BenedictKing/mobile-bridge/internal/jsoncompat"
)

// readNotificationObject reads one complete JSON object. A missing file
// denotes an uninitialized store; callers decide how other errors are shown.
func readNotificationObject(path string) (*jsoncompat.Object, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return jsoncompat.NewObject(), nil
	}
	if err != nil {
		return nil, err
	}
	value, err := jsoncompat.Unmarshal(raw)
	if err != nil {
		return nil, fmt.Errorf("解析 %s: %w", path, err)
	}
	object, ok := value.(*jsoncompat.Object)
	if !ok {
		return nil, fmt.Errorf("%s 顶层必须是对象", path)
	}
	return object, nil
}
