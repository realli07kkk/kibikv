# KibiKV 的 1024 slot 协议。只使用测试框架创建的实例，不触碰外部服务。
start_server {tags {"kibikv external:skip cluster:skip needs:debug"} overrides {codis-enabled yes databases 16}} {
    test {KibiKV hashes the first tag including empty tags and binary bytes} {
        # 与 Go 分片用例共用的固定向量，Tcl 端不调用被测哈希计算期望值。
        set binary [binary format H* 62696e6172793aff7b00807d0d0a]
        set client [valkey_client]
        foreach proto {2 3} {
            $client hello $proto
            assert_equal {0 861 642 0 0 362 432 780 479} \
                [$client slotshashkey "" k user:1 x{} {{}x{1}} pre{alpha}{other} "broken\{" {{{a}}} $binary]
        }
        $client close
    }

    if {!$::singledb} {
        test {KibiKV tag index follows SWAPDB and RDB reload across logical DBs} {
            r select 15
            r mset x{alpha} first y{alpha} second
            r select 0
            r set plain zero
            assert_equal OK [r swapdb 0 15]
            assert_equal OK [r debug reload]
            assert_equal {first second} [r mget x{alpha} y{alpha}]
            assert_equal {{362 2}} [r slotsinfo]
            assert_equal OK [r slotscheck]
            assert_match {OK keys=2 tagged=2 slots_used=1*} [r debug codis-tagindex-assert]
            r select 15
            assert_equal zero [r get plain]
            assert_equal OK [r slotscheck]
            assert_match {OK keys=1 tagged=0 slots_used=1*} [r debug codis-tagindex-assert]
            r select 0
        }
    }

    test {KibiKV SLOTSRESTORE rejects an entire invalid batch before replacing keys} {
        r set a original
        r set b replacement
        set payload [r dump b]
        assert_error {*checksum*} {r slotsrestore a 0 $payload c 0 broken}
        assert_error {*expire time*} {r slotsrestore a 0 $payload c 9223372036854775807 $payload}
        assert_equal original [r get a]
        assert_equal 0 [r exists c]
        assert_equal OK [r slotsrestore a 60000 $payload a 0 $payload c 60000 $payload]
        assert_equal {replacement replacement} [r mget a c]
        assert_equal -1 [r pttl a]
        assert_range [r pttl c] 1 60000
        assert_equal OK [r slotscheck]
    }
}

start_server {tags {"kibikv external:skip cluster:skip needs:debug"} overrides {codis-enabled yes appendonly yes appendfsync always}} {
    test {KibiKV AOF replay preserves absolute expiration and repeated-key order} {
        r set a v1
        r set b v2
        set a [r dump a]
        set b [r dump b]
        r slotsrestore u{a} 60000 $a u{a} 0 $b v{a} 60000 $a
        set expiry [r pexpiretime v{a}]
        assert {$expiry > 0}
        assert_equal OK [r debug loadaof]
        assert_equal {v2 v1} [r mget u{a} v{a}]
        assert_equal -1 [r pexpiretime u{a}]
        assert_equal $expiry [r pexpiretime v{a}]
        assert_equal OK [r slotscheck]
    }
}

# 迁移连接使用引擎自己的 TCP 协议。验证同步和异步路径对源库及其副本的影响。
start_server {tags {"kibikv network repl external:skip cluster:skip tls:skip"} overrides {codis-enabled yes databases 16 repl-diskless-sync-delay 0}} {
    set src [srv 0 client]
    set shost [srv 0 host]
    set sport [srv 0 port]
    $src select 0
    $src mset a{move} one b{move} two isolated keep
    start_server {overrides {codis-enabled yes databases 16 repl-diskless-load swapdb}} {
        set replica [srv 0 client]
        test {KibiKV replica builds the slot index on full sync} {
            $replica select 0
            $replica replicaof $shost $sport
            wait_for_sync $replica
            assert_equal {one two keep} [$replica mget a{move} b{move} isolated]
            assert_equal OK [$replica slotscheck]
        }
        start_server {overrides {codis-enabled yes databases 10}} {
            set dst [srv 0 client]
            set host [srv 0 host]
            set port [srv 0 port]
            $dst select 0

            test {KibiKV migrates the whole tag and replicates the confirmed deletion} {
                assert_equal 2 [$src slotsmgrttagone $host $port 5000 a{move}]
                assert_equal {one two} [$dst mget a{move} b{move}]
                assert_equal 0 [$dst exists isolated]
                wait_for_ofs_sync $src $replica
                foreach c [list $src $replica] {
                    assert_equal 0 [$c exists a{move} b{move}]
                    assert_equal keep [$c get isolated]
                    assert_equal OK [$c slotscheck]
                }
            }

            if {!$::singledb} {
                test {KibiKV refuses a wrong target DB before sending any restore} {
                    $src select 15
                    $src set keep15 value
                    assert_error {*select failed*} {$src slotsmgrtone $host $port 5000 keep15}
                    assert_equal value [$src get keep15]
                    assert_equal 0 [$dst exists keep15]
                    $src select 0
                }
            }

            test {KibiKV fences same-tag writes and keeps unacknowledged keys on cancel} {
                $src mset x{async} one y{async} two
                set mover [valkey_deferring_client -2]
                $mover select 0
                $mover read
                $dst client pause 10000 write
                $mover slotsmgrttagone-async $host $port 5000 100 65536 x{async}
                wait_for_condition 100 10 {
                    [dict exists [$src slotsmgrt-async-status] sending_msgs] &&
                    [dict get [$src slotsmgrt-async-status] sending_msgs] > 0
                } else {
                    fail "No pending async migration"
                }
                # 普通 Tcl 客户端会把数组中的错误直接抛出。逐行核对状态码和内嵌错误。
                set check [valkey_client -2]
                $check select 0
                $check readraw 1
                foreach key {x{async} z{async}} {
                    assert_equal {*2} [$check slotsmgrt-exec-wrapper $key set $key blocked]
                    assert_equal :1 [$check read]
                    assert_equal {-ERR the specified key is being migrated} [$check read]
                }
                $check close
                assert_equal {2 OK} [$src slotsmgrt-exec-wrapper isolated set isolated changed]
                assert_equal 1 [$src slotsmgrt-async-cancel]
                assert_error {*interrupted: canceled*} {$mover read}
                $mover close
                $dst client unpause
                assert_equal OK [$src slotsmgrt-async-fence]
                wait_for_ofs_sync $src $replica
                foreach c [list $src $replica] {
                    assert_equal {one two changed} [$c mget x{async} y{async} isolated]
                    assert_equal 0 [$c exists z{async}]
                    assert_equal OK [$c slotscheck]
                }
            }

            test {KibiKV retries the original async target and deletes only after ACK} {
                assert_equal 2 [$src slotsmgrttagone-async $host $port 5000 100 65536 x{async}]
                assert_equal {one two} [$dst mget x{async} y{async}]
                wait_for_ofs_sync $src $replica
                foreach c [list $src $replica] {
                    assert_equal 0 [$c exists x{async} y{async}]
                    assert_equal OK [$c slotscheck]
                }
                assert_equal OK [$dst slotscheck]
            }
        }
    }
}
