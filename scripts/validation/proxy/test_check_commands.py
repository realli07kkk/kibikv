import unittest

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

    def test_no_argument_echo_or_empty_pass(self):
        for lines in ([], ["# empty"], ["AUTH private"]):
            with self.assertRaises(ValueError) as err:
                check(lines, inventory())
            self.assertNotIn("private", str(err.exception))


if __name__ == "__main__":
    unittest.main()
