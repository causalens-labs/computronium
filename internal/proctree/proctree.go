// Package proctree starts a child so that it and every process it starts can be killed together: on Unix through the
// process group the caller's SysProcAttr asks for, on Windows through a job object of its own.
package proctree
