import json
import unittest

import verify


def run():
    events = []
    for pkg, names in verify.TESTS.items():
        event = {"Action": "pass", "Package": "tosub2-go-port/" + pkg}
        for name in names:
            if name == verify.INVENTORY:
                for phase, choices, disk in [
                    ("item-commit", ["partial","complete","complete"], "partial"),
                    ("batch-commit", ["complete"] * 3, "pending"),
                ]:
                    label = name + "/" + phase
                    for step, status in zip(["reopen","after-confirm","after-conflicts",
                                             "after-exact-replay"], choices + ["complete"]):
                        version = 1 if step == "after-exact-replay" else 2
                        saved = "complete" if version == 1 else disk
                        line = f"{step} GET={status} disk={saved} schema={version} protected_generations=2"
                        events.append(dict(event, Test=label, Action="output", Output=line))
                    events.append(dict(event, Test=label))
            if name == verify.BINDING:
                events.extend(dict(event, Test=name+"/"+part) for part in verify.BINDINGS)
            events.append(dict(event, Test=name))
        events.append(event)
    return events


def check(events):
    return verify.validate(map(json.dumps, events))


class Evidence(unittest.TestCase):
    def test_complete(self):
        lines = check(run())
        self.assertEqual(sum(x.startswith("PASS ") for x in lines), 19)
        self.assertEqual(sum(" GET=" in x for x in lines), 8)

    def test_omission(self):
        rows = run()
        for i in range(len(rows)):
            with self.assertRaises(ValueError, msg=str(i)):
                check(rows[:i]+rows[i+1:])

    def test_extra(self):
        for action in ["fail", "build-fail", "skip"]:
            with self.assertRaises(ValueError):
                check(run()+[dict(Action=action)])
        with self.assertRaises(ValueError):
            check(run()+[run()[0]])

    def test_evidence(self):
        for key, value in [("schema=2", "schema=1"), ("GET=partial", "GET=complete"),
                           ("protected_generations=2", "protected_generations=3")]:
            rows = run()
            self.assertIn(key, rows[0]["Output"])
            rows[0]["Output"] = rows[0]["Output"].replace(key, value)
            with self.assertRaises(ValueError):
                check(rows)

    def test_package(self):
        rows = run()
        for row in rows:
            if row.get("Test") == verify.MAINTENANCE:
                row["Package"] = "tosub2-go-port/internal/inventory"
        with self.assertRaises(ValueError):
            check(rows)


if __name__ == "__main__":
    unittest.main()
