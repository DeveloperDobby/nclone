This directory is intentionally empty.

rclone's standard backend test suite (`fstest/fstests`) looks for
`fstest/testserver/init.d` in a parent of the directory the tests run in and
refuses to start without it. The Notion backend tests start their own mock
server, so no start script is needed here.
