package compcclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// ImageRef names a tenant's image on an infra node by the node's image id.
type ImageRef struct {
	NodeRef
	Image string
}

func (i ImageRef) path(rest ...string) string {
	return i.NodeRef.path(append([]string{"images", i.Image}, rest...)...)
}

// ListImages lists the tenant's images on a node.
func (c *Client) ListImages(ctx context.Context, n NodeRef) (ImageList, error) {
	return call[ImageList](ctx, c, http.MethodGet, n.path("images"), nil)
}

// CreateImage creates an unbuilt image; BuildImage builds it.
func (c *Client) CreateImage(ctx context.Context, n NodeRef, body ImageSpecIn) (Image, error) {
	return call[Image](ctx, c, http.MethodPost, n.path("images"), body)
}

// GetImage returns an image.
func (c *Client) GetImage(ctx context.Context, i ImageRef) (Image, error) {
	return call[Image](ctx, c, http.MethodGet, i.path(), nil)
}

// UpdateImage replaces an unbuilt, ready or failed image's spec; a base image or build change resets it to unbuilt.
func (c *Client) UpdateImage(ctx context.Context, i ImageRef, body ImageSpecIn) (Image, error) {
	return call[Image](ctx, c, http.MethodPut, i.path(), body)
}

// BuildImage queues an unbuilt, failed or ready image's build with env, which is never stored.
func (c *Client) BuildImage(ctx context.Context, i ImageRef, env map[string]string) (Image, error) {
	var body BuildImageJSONRequestBody
	if len(env) > 0 {
		body.Env = &env
	}
	return call[Image](ctx, c, http.MethodPost, i.path("build"), body)
}

// DeleteImage deletes an image.
func (c *Client) DeleteImage(ctx context.Context, i ImageRef) error {
	return c.do(ctx, http.MethodDelete, i.path(), nil, nil)
}

// GetImageBuildLog streams the tail of an image's build output; the caller closes it.
func (c *Client) GetImageBuildLog(ctx context.Context, i ImageRef) (io.ReadCloser, error) {
	return c.raw(ctx, i.path("build-log"))
}

// RunCommand queues a command on a fresh VM of a ready image.
func (c *Client) RunCommand(ctx context.Context, i ImageRef, body RunCommandInBody) (Command, error) {
	return call[Command](ctx, c, http.MethodPost, i.path("commands"), body)
}

// ListCommands lists one page of an image's commands.
func (c *Client) ListCommands(ctx context.Context, i ImageRef, limit int, cursor string) (PageCommand, error) {
	return call[PageCommand](ctx, c, http.MethodGet, i.path("commands")+query(limit, cursor, nil), nil)
}

// GetCommand returns a command of an image.
func (c *Client) GetCommand(ctx context.Context, i ImageRef, command string) (Command, error) {
	return call[Command](ctx, c, http.MethodGet, i.path("commands", command), nil)
}

// CancelCommand cancels a command; its teardown still runs.
func (c *Client) CancelCommand(ctx context.Context, i ImageRef, command string) (Command, error) {
	return call[Command](ctx, c, http.MethodPost, i.path("commands", command, "cancel"), nil)
}

// GetCommandLog streams the last tail bytes (0: the server's default) of a phase's stdout or stderr; the caller closes it.
func (c *Client) GetCommandLog(ctx context.Context, i ImageRef, command, phase, stream string, tail int64) (io.ReadCloser, error) {
	q := url.Values{}
	if tail > 0 {
		q.Set("tail", strconv.FormatInt(tail, 10))
	}
	return c.raw(ctx, i.path("commands", command, "logs", phase, stream)+query(0, "", q))
}
