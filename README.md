> **Unofficial fork.** This is a fork of [openappsec/smartsync-shared-files](https://github.com/openappsec/smartsync-shared-files), maintained for use with [openappsec-ui](https://github.com/benerages/openappsec-ui) and local management. It is not affiliated with or supported by Check Point. Please report problems with this fork here, not upstream.

## This fork

`docker build -f build/package/Dockerfile -t openappsec-smartsync-shared-files .` builds the image. `ghcr.io/benerages/openappsec-smartsync-shared-files` has the finished one, for x64; it replaces `ghcr.io/openappsec/smartsync-shared-files` without other changes.

Changes to upstream:

- Temporary files are kept for 4 hours instead of 2 (`FILESYSTEM_DB_TTL`). SmartSync reads the data for the next window about 2 hours after writing it, so it was often just gone. Data with too few sources (`msrv/carry-on.data`) is kept for 28 hours, because our SmartSync looks for it in the windows of the last 24 hours.
- A file that is written again is kept for the full time from then on.
- A directory that the service may not read, such as `lost+found`, is left out of a list, and special characters in a prefix are taken literally.
- A file that expires while a list is made no longer shortens the list or stops the service.
- Paths and prefixes of requests are checked.
- A file is written completely before it replaces the old one. With upstream, a full disk or a crash destroys what was learned, and others can read half a file.
- The routing of a request stays its own until its handler has ended, also after the timeout, and only a PUT writes a file.
- A directory that is asked for and cannot be read is an error, not an empty list.
- Temporary files also expire if the clock was wrong when they were written, and empty directories are removed.
- The log level is `info`. Upstream uses `debug`, which writes everything that is learned into the log. `LOG_LEVEL=debug` turns it on again.
- Built with current versions of Go and Alpine, and with updated libraries. Upstream uses Go 1.18 and Alpine 3.13, which no longer get fixes.
- `.github/`: unit tests, a test of the running service, and the image.

---

<div align=center>
<img src="https://i2-s3-ui-static-content-prod-10.s3.eu-west-1.amazonaws.com/elpis/tree-no-bg-256.png" width="100" height="100"> 
<h1>openappsec/smartsync-shared-files</h1>
</div>

## About

open-appsec is a machine learning security engine that preemptively and automatically prevent threats against Web Application & APIs.

open-appsec smartsync-shared-files service provides and interface to physical storage used by smartsync service for storing learning data

## open-appsec smartsync-shared-files service compilation instructions

### Prequisites

In order to build the service process - golang 1.26 or newer must be deployed on build machine.
Instructions how to install golang can be found here: https://go.dev/doc/install

(The above is not needed when building the service as a container)

### Compiling smartsync-shared-files service process

1. Clone this repository 
2. Build using golang

```bash
 $ git clone https://github.com/benerages/openappsec-smartsync-shared-files.git
 $ cd openappsec-smartsync-shared-files/
 $ go build -o server ./cmd/server/main.go
```

### Building smartsync-shared-files service container

1. Clone this repository 
2. Build docker image using docker client

```bash
 $ git clone https://github.com/benerages/openappsec-smartsync-shared-files.git
 $ cd openappsec-smartsync-shared-files/
 $ docker build -f build/package/Dockerfile . -t smartsync-shared-files
```

## License
open-appsec/smartsync-shared-files is open source and available under the Apache 2.0 license.
