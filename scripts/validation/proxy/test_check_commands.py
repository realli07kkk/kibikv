import unittest

if __package__:
    from .check_commands import check, inventory
else:
    from check_commands import check, inventory


class CommandCheckTest(unittest.TestCase):
    def test_inventory_and_counts(self):
        result = check(["# Commandstats", "cmdstat_httl:calls=42,usec=210", "cmdstat_client|setinfo:calls=2",
                        "sintercard", "MSETEX", "FLUSHALL", "my.ext", "HTTL"], inventory())
        self.assertEqual(result[0], dict(command="HTTL", calls=43, route="key", verdict="routed"))
        self.assertEqual([(x["route"], x["verdict"]) for x in result[1:]],
                         [("restricted", "review"), ("same_tag", "review"), ("same_tag", "review"), ("denied", "blocked"), ("unknown", "blocked")])

    def test_exact_subcommands(self):
        result = check(["cmdstat_function|load:calls=10", "FUNCTION|LIST", "CLIENT|PAUSE", "CLIENT|FAKE",
                        "ACL|WHOAMI", "acl|setrole", "command|info", "INFO|AGGREGATE", "slotsmapping"], inventory())
        self.assertEqual([x["route"] for x in result],
                         ["denied", "restricted", "denied", "unknown", "restricted", "denied",
                          "restricted", "restricted", "restricted"])

    def test_all_contract_rows_round_trip(self):
        matrix = inventory()
        self.assertTrue(matrix)
        # 兼容性清单含受限子命令、带连字符的名称和 Proxy 本地扩展。
        # 两种输入必须命中同一条策略，不能退回顶层命令的默认判定。
        for lines, count in ((list(matrix), 1),
                             ([f"cmdstat_{name.lower()}:calls=7,usec=42" for name in matrix], 7)):
            rows = check(lines, matrix)
            self.assertEqual(len(rows), len(matrix))
            for row in rows:
                name = row["command"]
                route = matrix[name]
                expected = {"key": "routed", "denied": "blocked"}.get(route, "review")
                self.assertEqual(row, dict(command=name, route=route, calls=count, verdict=expected))

    def test_no_argument_echo_or_empty_pass(self):
        for lines in ([], ["# empty"], ["AUTH private"]):
            with self.assertRaises(ValueError) as err:
                check(lines, inventory())
            self.assertNotIn("private", str(err.exception))


if __name__ == "__main__":
    unittest.main()
