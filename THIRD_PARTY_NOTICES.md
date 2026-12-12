# KibiKV distribution notices

[LICENSE](LICENSE) covers KibiKV's own contributions. Retain the separate
[CodisLabs](MIT-LICENSE.txt) and [Wandoujia](wandoujia_license.txt) MIT notices.
The upstream project is [Codis](https://github.com/CodisLabs/codis).
Other components retain their own copyrights, licenses and distribution conditions.

Paths below refer to this source tree. Built distributions carry copies under
`licenses/` and in the console's `assets/node_modules/`, alongside the three
project license files and [AUTHORS.md](AUTHORS.md). Keep these files together.

## Storage and allocation

- [Valkey 9.2.2](https://github.com/valkey-io/valkey/blob/9.2.2/COPYING) is
  distributed with local slot, migration and RDB export changes. See
  `extern/valkey-9.2.1/COPYING` (BSD-3-Clause, Valkey contributors and Redis Ltd.)
  and the component-specific texts under `LICENSES/` and `deps/`. The directory
  retains its original import version. The official tool names and server
  identification remain Valkey.
- The engine includes code from libvalkey, Lua, fpconv, fast_float, HDR Histogram,
  lz4 and jemalloc. Preserve the accompanying notices, including those in source
  headers. The build can select different allocators on different platforms.
- The CGO Proxy uses [spinlock/jemalloc-go](https://github.com/spinlock/jemalloc-go/tree/e81523fb8524)
  and [jemalloc 5.2.1](https://github.com/jemalloc/jemalloc/blob/5.2.1/COPYING).
  The allocator carries a BSD two-clause license with file-specific exceptions
  in `third_party/jemalloc-go/jemalloc-5.2.1/COPYING`. No separate license
  for the Go wrapper was found in the checked-in module. Confirm permission for
  that wrapper with its rightsholder before distributing the CGO build.

## Migration and RDB analysis

- [RedisShake](https://github.com/tair-opensource/RedisShake/commit/ec0b08a6e3f804b202a87b58180473696e8d0700)
  is based on v4.8.0 plus two subsequent upstream commits. Copyright (c) 2019
  Alibaba Inc. See the [original MIT license](https://github.com/tair-opensource/RedisShake/blob/ec0b08a6e3f804b202a87b58180473696e8d0700/license.txt)
  in `pkg/shake/license.txt` and the local change log in `pkg/shake/README.md`.
  `pkg/shake/client/proto/license.txt` identifies a port of go-redis.
  [go-redis](licenses/go-redis.txt) carries BSD-2-Clause terms.
  The CRC16 implementation retains the Georges Menie and Salvatore Sanfilippo
  notices in `pkg/shake/utils/crc16.go`.
- The [hdt3213/rdb v1.3.2 fork](https://github.com/HDT3213/rdb/blob/v1.3.2/LICENSE)
  retains its Go module identity and Apache-2.0 license. Local changes for
  Valkey and Redis snapshots are documented in `third_party/rdb/README.md`.
  The LZF decoder credits [golzf](https://github.com/zhuyie/golzf)
  under its [MIT license](licenses/golzf-MIT.txt).

## Console

| Component | Notice |
| --- | --- |
| AngularJS 1.8.3 | MIT, `angular/LICENSE.md` |
| convert-string 0.1.0, convert-hex 0.1.0 and sha256 0.2.0 | MIT per each package README, [notice](licenses/convert-sha256-MIT.txt) |
| CryptoJS 3.1.2 embedded in sha256 | Jeff Mott, [original three-clause terms](https://storage.googleapis.com/google-code-archive/v2/code.google.com/crypto-js/wiki/License.wiki), [copy](licenses/crypto-js-3.1.2.txt) |
| jQuery 3.7.1 | MIT, `jquery/LICENSE.txt`. Present in the source tree only |
| Highcharts and Highcharts More 13.1.1 | Highsoft AS, `highcharts/license.txt` |

**Highcharts requires a separate rights check before redistribution.**
The console includes Highsoft software. Review the
[commercial agreement](https://www.highcharts.com/license),
[non-commercial terms](https://www.highcharts.com/license-eula) and
[licensing FAQ](https://shop.highcharts.com/faq) for the intended use,
including bundling, customer installation and hosted services. The project MIT
license does not grant these rights. No distribution entitlement has been
verified here. Keep the vendor notices and confirm the required permissions
before publishing a package or deploying this console.

## Go dependencies

The packaging step records linked module names and versions in
`licenses/go/modules.tsv` and copies available license files, notices and patent
statements from their resolved source directories. This includes the AWS SDK
for Go v2 and the etcd client. The Go toolchain's runtime license also ships
with the artifacts. Review this inventory when changing versions, build tags
or target platforms. The external etcd service is deployed separately.
Archived source trees under `extern/deprecated` retain their own notices
and are excluded from the build.
