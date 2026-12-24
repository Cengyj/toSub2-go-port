import unittest

from audit import RETRY, STATES, WIDTHS, check_geometry, check_retry
from report import compare

def rows():
    return [[s,w,w-30,1 if w<600 else 7,0,40,None if w<600 else 10,2,0,135,130,60,0,0]
            for s in STATES for w in WIDTHS]

class Layout(unittest.TestCase):
    def test_matrix(self):
        data=rows()
        check_geometry(data)
        for bad in [data[:-1], [data[0]] + data[:-1], data[::-1]]:
            with self.assertRaises(ValueError):
                check_geometry(bad)
        data[0][6]=0
        with self.assertRaises(ValueError):
            check_geometry(data)

    def test_retry(self):
        check_retry(RETRY)
        for field, value in [('recovered',False),('freshRequests',1),('writes',1),('locked',1)]:
            with self.assertRaises(ValueError):
                check_retry({**RETRY,field:value})

    def test_wide(self):
        self.assertIn("已选计数模拟为 2000",compare([("wide",(rows(),RETRY))],True,"wide"))
        self.assertNotIn("已选计数模拟为 2000",compare([("regular",(rows(),RETRY))],True))

    def test_last(self):
        a=('old',(rows(),dict(RETRY,locked=False,repeated=1)))
        b=('new',(rows(),RETRY))
        compare([a,b],True)
        with self.assertRaises(ValueError):
            compare([b,a],True)
        for column,value in [(4,1),(6,3),(8,1),(9,129),(12,1),(13,1)]:
            bad=rows()
            bad[-1][column]=value
            with self.assertRaises(ValueError):
                compare([a,('bad',(bad,RETRY))],True)

if __name__=='__main__':
    unittest.main()
