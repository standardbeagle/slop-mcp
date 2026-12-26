package registry

import (
	"context"
	"os/exec"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// groupGrace is how long the processes a server left behind have to end after
// they were asked to, before they are killed.
var groupGrace = 2 * time.Second // shorter or longer in tests

// groupTransport starts a server that leads a process group (leadGroup) and
// ends the whole group with the connection. The SDK ends only the process it
// started, which for npx, uvx or sh -c is not the server itself.
type groupTransport struct {
	*mcp.CommandTransport
}

func (t groupTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.CommandTransport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &groupConnection{Connection: conn, cmd: t.Command}, nil
}

type groupConnection struct {
	mcp.Connection
	cmd *exec.Cmd
	end sync.Once // later the group's number may be another's
}

func (c *groupConnection) Close() error {
	err := c.Connection.Close()
	c.end.Do(func() { endGroup(c.cmd, groupGrace) })
	return err
}
