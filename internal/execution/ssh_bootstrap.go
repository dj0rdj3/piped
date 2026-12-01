package execution

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strconv"
	"time"

	"piped/internal/lifecycle"
	"piped/internal/secrets"
)

// sshBootstrap exchanges echo-free sudo and environment frames before granting
// terminal input. Each frame is sent once and erased after its write completes.
type sshBootstrap struct {
	session     interface{ Start(string) error }
	input       io.Writer
	command     string
	password    []byte
	environment []secrets.Variable
	ready       <-chan struct{}
	started     <-chan struct{}
}

func (b sshBootstrap) start(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := b.session.Start(b.command); err != nil {
		return err
	}
	if len(b.password) > 0 {
		line := append(append([]byte(nil), b.password...), '\n')
		err := writeSSHFrame(b.input, line)
		clear(line)
		if err != nil {
			return err
		}
	}
	if len(b.environment) > 0 {
		timer := time.NewTimer(lifecycle.EnvironmentTimeout)
		defer timer.Stop()
		select {
		case <-b.ready:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("remote environment initialization timed out")
		}
		payload := []byte{}
		for _, variable := range b.environment {
			encoded := make([]byte, base64.StdEncoding.EncodedLen(len(variable.Value)))
			base64.StdEncoding.Encode(encoded, variable.Value)
			payload = append(payload, variable.Name...)
			payload = append(payload, '\n')
			payload = strconv.AppendInt(payload, int64((len(encoded)+1023)/1024), 10)
			payload = append(payload, '\n')
			for len(encoded) > 0 {
				size := min(len(encoded), 1024)
				payload = append(payload, encoded[:size]...)
				payload = append(payload, '\n')
				clear(encoded[:size])
				encoded = encoded[size:]
			}
		}
		err := writeSSHFrame(b.input, payload)
		clear(payload)
		if err != nil {
			return err
		}
		select {
		case <-b.started:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("remote environment initialization timed out")
		}
	}
	return nil
}

func writeSSHFrame(writer io.Writer, frame []byte) error {
	written, err := writer.Write(frame)
	if written != len(frame) && err == nil {
		return io.ErrShortWrite
	}
	return err
}
