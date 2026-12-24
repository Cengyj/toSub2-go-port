from pathlib import Path
import shutil
root=Path(__file__).resolve().parent
p=root/'profile/internal/inventory'
f=p/'scan_darwin.go'
s=f.read_text().replace('"os"','"os"\n "time"')
a=s.index('func (r *Repository) readDirectoryItem(')
h=s[:a].replace('return r.portableRecords(ctx, dir)','trialStage[11]++; return r.portableRecords(ctx, dir)')
b=s[a:]
b=b.replace('fd, err := unix.Openat','at:=time.Now(); trialStage[10]++; fd, err := unix.Openat')
b=b.replace('f := os.NewFile', 'trialStage[0]+=time.Since(at).Nanoseconds();at=time.Now(); f := os.NewFile')
b=b.replace('defer f.Close()', 'trialStage[1]+=time.Since(at).Nanoseconds();defer func(){at:=time.Now(); f.Close();trialStage[8]+=time.Since(at).Nanoseconds()}();at=time.Now()')
b=b.replace('if privatefile.Verify(f)', 'trialStage[2]+=time.Since(at).Nanoseconds();at=time.Now();if privatefile.Verify(f)')
b=b.replace('var saved record', 'trialStage[3]+=time.Since(at).Nanoseconds();var saved record')
b=b.replace('after, err := f.Stat()', 'at=time.Now(); after, err := f.Stat()')
b=b.replace('return r.projectItem(ctx, id, &saved, expected)','trialStage[6]+=time.Since(at).Nanoseconds();at=time.Now(); row,err:=r.projectItem(ctx,id,&saved,expected);trialStage[7]+=time.Since(at).Nanoseconds();return row,err')
f.write_text(h+b)
f=p/'repository.go'
s=f.read_text().replace('data, err := privatefile.ReadSized','at:=time.Now(); data, err := privatefile.ReadSized').replace('if err != nil || authmaterial.DecodeInventoryMetadata(data, value) != nil {','trialStage[4]+=time.Since(at).Nanoseconds();at=time.Now(); if err != nil || authmaterial.DecodeInventoryMetadata(data, value) != nil {').replace('return opened, nil\n}', 'trialStage[5]+=time.Since(at).Nanoseconds();return opened, nil\n}')
f.write_text(s)
