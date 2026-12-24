"""Small invented counter records for negative tests. No service or Go binary is run."""
from contextlib import redirect_stdout
from copy import deepcopy
import io
import json
from pathlib import Path
import tempfile
import unittest

import run


class OverflowReport(unittest.TestCase):
    def setUp(self):
        tmp=tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root=Path(tmp.name)
        self.meta=dict(candidate=run.digest(run.HERE/'first-gap.patch'),fixture=run.digest(run.HERE/'overflow.gotxt'),
                       append=3,rounds=2,variants={
                           'sparse':dict(binary='program-a',files={'fixture':'input'}),
                           'gap':dict(binary='program-b',files={'fixture':'input','run_index.go':'variant'})})
        self.runs=[]
        for serial,(turn,mode,variant) in enumerate(run.plan(2)):
            samples=[]
            revision=0
            for index,stage in enumerate(run.stages(mode,3)):
                appended=stage in ('first-loss','more','other')
                revision+=int(appended)
                ranged=mode=='normal' and variant=='gap' and revision>0
                length=39219+revision
                slot=0 if appended or stage=='cold' else (index-run.stages(mode,3).index(stage))
                page=[1,1+length//30,(length+14)//15][slot]
                returned=min(15,length-15*(page-1))
                reads=returned+(3 if ranged else 25) if revision and slot==1 else returned
                samples.append(dict(Stage=stage,Revision=revision,Total=length,Page=page,Returned=returned,
                                    QueryNS=1000,CPUNS=700,CommitNS=500 if appended else 0,Allocated=200,Mallocs=20,
                                    GCPause=0,GC=0,Opened=reads,Bytes=reads*200,IndexBytes=204800,StreamBytes=196607 if not revision else 190000,
                                    MissingGroup=0 if revision else -1,MissingCount=0 if not revision else 1017,
                                    Ranges=ranged,Digest='invented-'+str(index)))
            self.runs.append(dict(round=turn,mode=mode,variant=variant,start=2*serial,end=2*serial+1,samples=samples,
                                  binary=self.meta['variants'][variant]['binary']))

    def publish(self):
        (self.root/'programs.json').write_text(json.dumps(self.meta))
        (self.root/'raw.jsonl').write_text(''.join(json.dumps(v)+'\n' for v in self.runs))

    def refuse(self,pattern):
        self.publish()
        with self.assertRaisesRegex(ValueError,pattern):
            run.summary(self.root,False)

    def test_valid_roundtrip_and_modified_csv(self):
        self.publish()
        with redirect_stdout(io.StringIO()):
            run.summary(self.root,False)
            run.summary(self.root,True)
        f=self.root/'summary.csv'
        f.write_bytes(f.read_bytes().replace(b'normal',b'changed',1))
        with self.assertRaisesRegex(ValueError,'summary mismatch'):
            run.summary(self.root,True)

    def test_missing_sample(self):
        self.runs[1]['samples'].pop()
        self.refuse('incomplete samples')

    def test_different_result(self):
        self.runs[-1]['samples'][4]['Digest']='not-the-same-page'
        self.refuse('Digest')

    def test_omitted_or_repeated_process(self):
        backup=deepcopy(self.runs)
        self.runs.pop()
        self.refuse('run schedule')
        self.runs=backup+[backup[-1]]
        self.refuse('run schedule')

    def test_overlap(self):
        self.runs[1]['start']=0
        self.refuse('process overlap')

    def test_wrong_variant(self):
        self.runs[1]['binary']=self.runs[0]['binary']
        self.refuse('changed program')

    def test_extra_change(self):
        self.meta['variants']['gap']['files']['fixture']='unexpected revision'
        self.refuse('different fixture code')

    def test_budget(self):
        self.runs[2]['samples'][0]['IndexBytes']=352*1024+1
        self.refuse('budget')

    def test_unexpected_ranges(self):
        self.runs[3]['samples'][4]['Ranges']=True
        self.refuse('unexpected ranges')

    def test_more_reads(self):
        self.runs[1]['samples'][6]['Opened']+=100
        self.refuse('higher inner-page candidate count')

    def test_claimed_gain_missing(self):
        candidate=self.runs[1]['samples'][6]
        candidate['Opened']=self.runs[0]['samples'][6]['Opened']
        self.refuse('missing benefit')


if __name__=='__main__':
    unittest.main()
