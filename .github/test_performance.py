import unittest

from performance import compare


class RegressionTests(unittest.TestCase):
    def test_thresholds(self):
        def run(time, size):
            return {("Proxy", "ns/op"): time, ("Proxy", "upstream-B/op"): size}

        base = [run(100, 100)] * 7
        for time, size, count, expected in [
            (80, 80, 7, False), (125, 105, 7, False),
            (126, 100, 5, False), (126, 100, 6, True),
            (100, 106, 7, True), (100, 101, 1, True),
        ]:
            with self.subTest(time=time, size=size, count=count):
                candidate = [run(time, size)] * count + base[count:]
                self.assertEqual(compare(base, candidate)[1], expected)
