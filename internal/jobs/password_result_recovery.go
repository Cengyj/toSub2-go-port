package jobs

import (
	"bytes"
	"errors"
	"os"
	"reflect"

	"tosub2-go-port/internal/protocol"
)

// Capture both files before acquiring the ordinary account lease, then verify
// them again while owning it. A sealed intent can be the sole successful
// receipt, or can rely on its matching result when the final intent write was
// interrupted. Neither is a resumable authentication session.
type passwordRecoveryEvidence struct {
	path       string
	result     []byte
	intent     []byte
	hasResult  bool
	hasIntent  bool
	completion *protocol.PasswordAddRecovery
}

func readPasswordRecoveryEvidence(path, email string) (passwordRecoveryEvidence, error) {
	e := passwordRecoveryEvidence{path: path}
	var err error
	e.result, err = readRegularJSON(path)
	e.hasResult = err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return e, errors.New("密码操作记录无法读取，未覆盖凭据，私有结果已保留")
	}
	e.intent, err = readRegularJSON(protocol.PasswordAddIntentPath(path))
	e.hasIntent = err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return e, errors.New("密码派发记录无法读取，未覆盖凭据，私有结果已保留")
	}
	if e.hasIntent {
		e.completion, err = protocol.ReadPasswordAddRecovery(path, email)
		return e, err
	}
	if !e.hasResult {
		return e, nil
	}
	e.completion, err = protocol.ReadPasswordAddResult(path, email)
	if err != nil {
		return e, protocol.ErrPasswordAddUnconfirmed
	}
	return e, nil
}

func (e passwordRecoveryEvidence) observed() bool { return e.hasResult || e.hasIntent }

func (e passwordRecoveryEvidence) verify(email string) error {
	current, err := readPasswordRecoveryEvidence(e.path, email)
	if err != nil || e.hasResult != current.hasResult || e.hasIntent != current.hasIntent || !bytes.Equal(e.result, current.result) || !bytes.Equal(e.intent, current.intent) || !reflect.DeepEqual(e.completion, current.completion) {
		return errors.New("密码操作记录无法读取或已变化，未覆盖凭据，私有结果已保留")
	}
	return nil
}
