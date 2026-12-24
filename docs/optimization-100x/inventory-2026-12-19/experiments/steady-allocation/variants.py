"""Make trial files for Go overlays. No in-place edits to the source tree."""
import os
from pathlib import Path
import subprocess

def isolated_env():
    return {k: v for k, v in os.environ.items()
            if not k.startswith(("SUB2API_", "TOSUB2_", "AUDIT_", "SOAK_", "HELD_"))}


def change(s,a,b,n=1):
    if s.count(a)!=n: raise ValueError(a)
    return s.replace(a,b)

def altered(src, tag):
    changes={}
    def alter(name, fn):
        path=src/'internal'/name
        text=changes.get(path) or path.read_text()
        changes[path]=fn(text)
    for key in tag.split('+'):
        if key=='base':
            continue
        if key in ('b16','b32','b8'):
            alter('privatefile/bulk_darwin.go',lambda s:change(s,'make([]byte, 64<<10)','make([]byte, '+key[1:]+'<<10)'))
        elif key in ('stack','s48','s56','s32','s16','s20','s24','s28'):
            def proposal(s):
                s=change(s,'buf := make([]byte, 64<<10)','var buf ['+('64' if key=='stack' else key[1:])+'<<10]byte\n\tnameBuf:=make([]byte,0,256)')
                s=change(s,'data := buf\n','data := buf[:]\n')
                return change(s,'if err := visit(name, v); err != nil {','nameBuf=append(nameBuf[:0], name...)\n\t\t\tif err := visit(nameBuf, v); err != nil {')
            alter('privatefile/bulk_darwin.go',proposal)
        elif key in ('idle1','idle2','idle3'):
            def proposal(s):
                mark='// WalkVersions enumerates regular files'
                s=change(s,mark,'''// At most a small number of cleared buffers survive a walk. Contention
// falls back to a local allocation and never stalls a filesystem check.
var spareVersions = make(chan *[64<<10]byte, '''+key[-1]+''')

'''+mark)
                s=change(s,'buf := make([]byte, 64<<10)','''var buf *[64<<10]byte
    select {
    case buf = <-spareVersions:
    default:
        buf=new([64<<10]byte)
    }
    defer func() {
        clear(buf[:])
        select {
        case spareVersions <- buf:
        default:
        }
    }()''')
                return change(s,'data := buf\n','data := buf[:]\n')
            alter('privatefile/bulk_darwin.go',proposal)
        elif key=='stamps':
            def proposal(s):
                for index in ('i','_'):
                    s=change(s,'for '+index+', g := range idx.groups {','for i := range idx.groups {\n\t\tg := &idx.groups[i]')
                return s
            alter('replenish/run_order.go',proposal)
        elif key=='sum':
            def proposal(s):
                s=change(s,'func (g *runGroup) digest()','func (g *runGroup) digest(scratch []byte)')
                s=change(s,'g.hash.Sum(sum[:0])','g.hash.Sum(scratch[:0])')
                return change(s,'g.digest()', 'g.digest(w.scratch)',2)
            alter('replenish/run_groups.go',proposal)
        elif key=='page':
            def proposal(s):
                s=change(s,'r, err := s.loadRun(key.name.target(), key.name.id())','r := &rows[i]\n\t\t_, _, err := s.readJournal(key.name.target(), key.name.id(),r)')
                s=change(s,'r, err = s.resolveStarted(ctx, r)','*r, err = s.resolveStarted(ctx, *r)')
                return change(s,'\n\t\trows[i] = r\n','\n')
            alter('replenish/run_index.go',proposal)
        else:
            raise ValueError('unexpected variant '+key)
    return changes

def overlay(src, tag, tmp, env):
    mapping={}
    for name, text in altered(src,tag).items():
        dest=tmp/name.name
        dest.write_text(text)
        subprocess.run(['gofmt','-w',str(dest)],env=env,check=True)
        mapping[str(name)]=str(dest)
    return mapping
