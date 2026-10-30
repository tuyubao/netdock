# Xray protobuf 生成清单

本目录下的 Go 代码由官方 Xray-core `.proto` 源文件自动生成，禁止手工修改。
重新生成请执行 `tools/scripts/generate.sh`，脚本会校验上游源码与生成文件的哈希。

## 上游来源

| 项目 | 值 |
| --- | --- |
| 模块 | `github.com/xtls/xray-core` |
| 版本 | `v1.260327.1-0.20261021115930-1b1647cd9ddf` |
| 发行版本 | `v26.10.21` |
| Git commit | `1b1647cd9ddf0abc34b981d4611fc03bcac1ca74` |
| 模块归档 h1 | `h1:Eqz6sj4Up2NtymyVY2UtXNpHZqJGrMwKsXnGOySyUNI=` |

模块归档的 `h1:` 哈希由 sum.golang.org 签名发布，脚本在解压任何文件之前先校验该哈希。

## 生成工具

| 工具 | 版本 |
| --- | --- |
| protoc-gen-go | `v1.35.1` |
| protoc-gen-go-grpc | `v1.5.1` |
| bufbuild/protocompile | `v0.14.1` |
| google.golang.org/protobuf | `v1.35.1` |
| Go | `go1.22.10` |

编译使用纯 Go 实现 `bufbuild/protocompile`，不依赖 `protoc` 可执行文件，也不使用任何来源不明的预编译描述符。

## 上游 `.proto` 源文件

| 文件 | SHA-256 |
| --- | --- |
| `app/proxyman/command/command.proto` | `4b3e4e9ad1488af54429ef6a3948fc4d527033a526280d708e389883e264e7b0` |
| `app/proxyman/config.proto` | `7c92684bf96e40ba808428f8ca8c54507a955960469919c650f9032d34733e8c` |
| `app/stats/command/command.proto` | `aadeb6b30e2bd13782896fa7addba101f522ea99438f9511aa4d8f1d62dcf58a` |
| `common/geodata/geodat.proto` | `e17b538eb69d68e69109d019b31d9a7bd28d5156452f87498ebaf144ca69794d` |
| `common/net/address.proto` | `5d91454bf2f686b51a2eb6d3c2ef7590dcd1593efd990930bf47066d6b370db8` |
| `common/net/port.proto` | `e76c7e70f1ca2e2a0675b1e87bdb9cb75dce6527a2428567daff2445cf51aeaf` |
| `common/protocol/server_spec.proto` | `527e58650b52f5a465aa08e60a164b6578bff963ac4c5701f8869ab8b8668c87` |
| `common/protocol/user.proto` | `33e5c5ea3cbf330e7c526c6b0c93bc8f07a3f8b4cad579bf50698e3c544270e5` |
| `common/serial/typed_message.proto` | `e0d8b7fdc4557eae7c628130d909ad648e89f2f7bab68f44bdf8ddae08e1c711` |
| `core/config.proto` | `312ef0a4a9add73bbc044eab8864025fd8452ede49e7687fe75cccb17a749394` |
| `proxy/trojan/config.proto` | `354d54b823026a416725e864ec19ecd338a2e306637c464c865f34a4152a335b` |
| `proxy/vless/account.proto` | `1e03384298211ee21e666cf8a80f50eba16a3c054fdc07a4da13fe67d9b71dac` |
| `transport/internet/config.proto` | `aae8d7520e1214c78d823f2368e50f6b60048e4762df365ea927a9201deab9cc` |

## 上游描述符摘要

摘要是规范化 `FileDescriptorProto` 的 SHA-256（去掉 `go_package` 选项）。
它证明生成的 stub 与官方 `.proto` 描述的是同一套线格式，`internal/xraypb` 的测试会重新校验该摘要。

| 文件 | SHA-256 |
| --- | --- |
| `common/serial/typed_message.proto` | `b9321d1a3cd126dd90a59e85ab73f5a73089fdb673311afb35f416a895fba87e` |
| `common/protocol/user.proto` | `e80c2e254680b3ac9c8dba55005d91a7dc03af58063424cafa15670ef4b2efe9` |
| `core/config.proto` | `5d808b867d2a638851461255ac8349113812858bc397938b88c0a13f9534d5ae` |
| `app/proxyman/command/command.proto` | `95b551e7b936e29b9893e12198fe9c85010ea593e879dbcd026eff0994fb002f` |
| `common/net/address.proto` | `1583ea5fd459f3297712c8624bd55327f0697e17205bb8a66f64ed49670ea611` |
| `common/net/port.proto` | `98d8197ff7e00cdf43c276f98b01fbca28958cb4553cab367d66b004c98d36a7` |
| `transport/internet/config.proto` | `19a01b6b89cfd2a141c89d610e0f5d2aa13f15484b9802d708718d75b731d913` |
| `common/geodata/geodat.proto` | `b13c898c7493112c47abf063c10912aa3d5316ba687cbaa3101af5d8b0053b7b` |
| `app/proxyman/config.proto` | `9d043b656bb659be8cddaa763961a7e72bc5266191b2cb066cb7896afd828334` |
| `app/stats/command/command.proto` | `debae3ea3f9106bd52a9a49ec3577d2294a3e0f7de94986180dbefa34d691fa2` |
| `common/protocol/server_spec.proto` | `cd9df5cee02ea6241e7f8914042f2aa3a910f52c5a5ae43ddf2b85db898ab425` |
| `proxy/trojan/config.proto` | `08f2c4197d7ce9fb0c0963b6fc8f11e32eee09721b92c34ea07a85ccc946b599` |
| `proxy/vless/account.proto` | `115f7a4de580f66a27e9234d5e7a125664801a0b96af50c976eebe27a09b2723` |

## 生成的 Go 文件

| 文件 | SHA-256 |
| --- | --- |
| `internal/xraypb/app/proxyman/command/command.pb.go` | `03f5d8233169783774e045309ebddb2e9e35b060792fea5c4ac3fa2974e487dd` |
| `internal/xraypb/app/proxyman/command/command_grpc.pb.go` | `6792696dda039df318e8ab2a721296d74742a6e9aaba1e0ce52ebc629ddb0cfb` |
| `internal/xraypb/app/proxyman/config.pb.go` | `c7a4f8a5782b41edcd86e45a8c37286c8860d6b7d6f881619f8538b76580c9d9` |
| `internal/xraypb/app/stats/command/command.pb.go` | `49313d7a1a2426912bb3838d8b6f014f0d398f0685f9a8876c392346cea33c53` |
| `internal/xraypb/app/stats/command/command_grpc.pb.go` | `6ee510dc4306a5aea1ba2be40272eef94b7335265ad7c7c340bd588362190cce` |
| `internal/xraypb/common/geodata/geodat.pb.go` | `e9f03151030968baa6cf470486cbdcab96e1325b882ca07e3a1818123711e9e9` |
| `internal/xraypb/common/net/address.pb.go` | `1342a06e59453ee91b1193d40bfc1c414714b6c111584ec2a92765e30b388647` |
| `internal/xraypb/common/net/port.pb.go` | `cded6966e6251c052f049902dfb118729f9220592d816dc23aceb568d632baaf` |
| `internal/xraypb/common/protocol/server_spec.pb.go` | `4f43716cd62ac8cdc02b8a8587945806bff76d460ff4742c91067bf18c9ae099` |
| `internal/xraypb/common/protocol/user.pb.go` | `431c71f4538436b36bc083c9e56bded345e8dcdd965873789805f7100866b724` |
| `internal/xraypb/common/serial/typed_message.pb.go` | `dcf1354b62ea8167cdb9119deb71118ae78985e2f60ede786e248963aeafb398` |
| `internal/xraypb/core/config.pb.go` | `ca18d15762f4f1394fc5f53f5b0b1c29fd88fc29bfc2596fe10e81c46c9a32ef` |
| `internal/xraypb/proxy/trojan/config.pb.go` | `178b9e8618487191b22edf14a3358733cd0e70fdd251a8327921ba1c019c6a75` |
| `internal/xraypb/proxy/vless/account.pb.go` | `5811a8898da8dfb5772c6eb77cee233e4a5538995d833b586ffbdad47644961c` |
| `internal/xraypb/transport/internet/config.pb.go` | `3d386f845843d034d384bf68d3b2e35cd267f9e25417e69655b50b4f3a522c1e` |

生成文件的 Go import path 全部重写为 `netdock/internal/xraypb/...`，仓库中不保留任何上游模块路径。
