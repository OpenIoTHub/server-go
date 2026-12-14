# Server for OpenIoTHub

[简体中文](README.zh-CN.md)

[![Build Status](https://travis-ci.com/OpenIoTHub/server-go.svg?branch=master)](https://travis-ci.com/OpenIoTHub/server-go)

[![Get it from the Snap Store](https://snapcraft.io/static/images/badges/en/snap-store-white.svg)](https://snapcraft.io/server-go)
## OpenIoTHub IoT server

### If you need a self-hosted forwarding server, you can run this server yourself. The server must have the specified TCP and UDP ports open at the same time.
#### Once this server is set up, a [gateway](https://github.com/OpenIoTHub/gateway-go/releases ) can connect to the server you host yourself!

```
To keep the HTTP proxy configuration in Redis, turn Redis on in the config file: enabled: true
```
```
If the OpenIoTHub app cannot add an HTTP proxy after Redis is enabled, try running this in redis-cli: config set stop-writes-on-bgsave-error no
See: https://www.baidu.com/s?ie=UTF-8&wd=MISCONF Redis is configured to save RDB snapshots
127.0.0.1:6379> config set stop-writes-on-bgsave-error no
If it works normally once Redis is configured, ignore this note
```

```yaml
my_public_ip_or_domian: "" # Domain name or IP of the server running this software. Used when a command generates a token
logconfig:
  enablestdout: true # Whether to write logs to the console
  logfilepath: "./mylog.log" # Path of the log file. Empty means do not write a file
common:
  bind_addr: 0.0.0.0 # IP address the server listens on. By default it listens on every address
  tcp_port: 34320 # TCP port used by the server
  kcp_port: 34320 # KCP port used by the server (it is actually UDP)
  udp_p2p_port: 34321 # UDP port used by the server, for assisting P2P
  kcp_p2p_port: 34322 # KCP (UDP) port used by the server, for assisting P2P
  tls_port: 34321 # TLS port used by the server (it is actually TCP), for secure communication
  grpc_port: 34322 # gRPC port used by the server (it is actually TCP), for gRPC
  http_port: 80 # HTTP (TCP) port the server listens on, for the HTTP proxy
  https_port: 443 # HTTPS (TCP) port the server listens on, for the HTTPS proxy
security:
  login_key: HLLdsa544&*S # Server secret you set yourself. This is the default; change it when you run the server for your own use
  tls_Cert_file_path: ""
  tls_key_file_path: ""
  https_cert_file_path: ""
  https_key_file_path: ""
redisconfig:
  enabled: false # Whether to store the user's HTTP proxy configuration in Redis <---- turn Redis on here
  network: tcp  # Redis uses a TCP connection. The default is fine
  address: 127.0.0.1:6379 # Redis address. Localhost by default. Redis's default port is 6379; match your own Redis
  database: 0 # Redis database 0. Keep 0 if you are not sure
  needAuth: false # Whether Redis requires a password. The default is false. If your Redis needs a password, change false to true and set password below to that password
  password: "" # Redis password. Used when needAuth:true
```

You can install the pre-compiled binary (in several different ways),
use Docker.

Here are the steps for each of them:

## Install the pre-compiled binary

**homebrew tap** (only on macOS for now):

```sh
$ brew install OpenIoTHub/tap/server-go
```

**homebrew** (may not be the latest version):

```sh
$ brew install server-go
```
homebrew pr [server-go](https://github.com/Homebrew/homebrew-core/blob/master/Formula/server-go.rb)
```text
*** config file : 
/usr/local/etc/server-go/server-go.yaml
```

**snapcraft**:

```sh
$ sudo snap install server-go
```
```text
*** config file : 
/root/snap/server-go/current/server-go.yaml
```

**scoop**:

```sh
$ scoop bucket add OpenIoTHub https://github.com/OpenIoTHub/scoop-bucket.git
$ scoop install server-go
```

**deb/rpm**:

Download the `.deb` or `.rpm` from the [releases page][releases] and
install with `dpkg -i` and `rpm -i` respectively.
```text
*** config file : 
/etc/server-go/server-go.yaml
```


**Shell script**:

```sh
$ curl -sfL https://install.goreleaser.com/github.com/OpenIoTHub/server-go.sh | sh
```

**manually**:

Download the pre-compiled binaries from the [releases page][releases] and
copy to the desired location.

## Running with Docker

You can also use it within a Docker container. To do that, you'll need to
execute something more-or-less like the following:

```sh
$ docker run openiothub/server:latest
```

Note that the image will almost always have the last stable Go version.

[releases]: https://github.com/OpenIoTHub/server-go/releases
