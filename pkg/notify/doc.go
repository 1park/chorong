// Package notify provides a configurable, tool-agnostic event notification
// library with composable filtering, fan-out, and boundary sinks.
//
// Core event and notifier types remain independent of specific peer tools;
// integrations such as agentbus, decide, and external JSON-over-stdio command
// plugins live behind the SinkConfig boundary and an injectable Runner.
package notify
