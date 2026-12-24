#include <sys/attr.h>
#include <sys/stat.h>
#include <fcntl.h>
#include <unistd.h>
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <stdint.h>
#include <string.h>
#include <time.h>
#include <errno.h>
#include <sys/time.h>

static uint64_t recgen(int fd) {
  struct attrlist attr = {.bitmapcount=ATTR_BIT_MAP_COUNT,.commonattr=ATTR_CMN_RETURNED_ATTRS|ATTR_CMN_GEN_COUNT,.forkattr=ATTR_CMNEXT_RECURSIVE_GENCOUNT};
  uint32_t buf[128] = {0};
  int rc=fgetattrlist(fd,&attr,buf,sizeof(buf),FSOPT_ATTR_CMN_EXTENDED);
  printf("recursive rc=%d errno=%d len=%u common=%x fork=%x gen=%u recursive=%u %u\n",rc,rc==-1?errno:0,buf[0],buf[1],buf[5],buf[6],buf[7],buf[8]);
  return buf[7];
}
static void testgen(int dir) {
  int f=openat(dir,"gen.test",O_CREAT|O_WRONLY|O_EXCL,0600); assert(f>=0); assert(write(f,"1",1)==1);close(f);
  printf("creation     ");recgen(dir);
  f=openat(dir,"gen.test",O_RDWR);assert(f>=0);
  assert(pwrite(f,"2",1,0)==1);
  printf("same length  ");recgen(dir);
  fsync(f);close(f);printf("closed file  ");recgen(dir);
  fchmodat(dir,"gen.test",0644,0);printf("new mode     ");recgen(dir);
  assert(!unlinkat(dir,"gen.test",0));printf("removed      ");recgen(dir);
}
#define REQ (ATTR_CMN_RETURNED_ATTRS|ATTR_CMN_ERROR|ATTR_CMN_NAME)
#define BASE (REQ|ATTR_CMN_DEVID|ATTR_CMN_OBJTYPE|ATTR_CMN_CHGTIME|ATTR_CMN_MODTIME|ATTR_CMN_ACCESSMASK|ATTR_CMN_FILEID)
static struct {const char *name;unsigned attrs, file;int sz;} variants[]={
  {"full",BASE|ATTR_CMN_GEN_COUNT,ATTR_FILE_DATALENGTH,64},
  {"plain",BASE,ATTR_FILE_DATALENGTH,64},
  {"name",REQ,0,64},
  {"change",REQ|ATTR_CMN_FILEID|ATTR_CMN_CHGTIME,0,64},
  {"base",BASE,0,64},
  {"full_1M",BASE|ATTR_CMN_GEN_COUNT,ATTR_FILE_DATALENGTH,1024},
  {"full_8K",BASE|ATTR_CMN_GEN_COUNT,ATTR_FILE_DATALENGTH,8},
};
static void walk(int dir,int j,int n,int vol) {
  int fd=openat(dir,".",O_RDONLY|O_DIRECTORY);
  assert(fd>=0);
  struct attrlist attr={.bitmapcount=ATTR_BIT_MAP_COUNT,.commonattr=variants[j].attrs,.fileattr=variants[j].file};
  static uint8_t buf[1024*1024];
  unsigned long got=0; int calls=0,err=0;
  uint64_t start=clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
  for (;;) {
    int cnt=getattrlistbulk(fd,&attr,buf,variants[j].sz*1024,FSOPT_ATTR_CMN_EXTENDED);
    if(cnt==0)break;
    if(cnt<0){perror("bulk");break;}
    got+=cnt;calls++;
    uint8_t *data=buf;
    for(int i=0;i<cnt;i++){
      uint32_t *u=(uint32_t*)data;
      if(u[1]!=(variants[j].attrs&~ATTR_CMN_ERROR)||u[4]!=variants[j].file)err++;
      if(!*u||*u>variants[j].sz*1024)abort();
      data+=*u;
    }
  }
  uint64_t dt=clock_gettime_nsec_np(CLOCK_UPTIME_RAW)-start;
  close(fd);
  if(got!=n || err)fprintf(stderr,"bad count %lu err %d\n",got,err);
  printf("%s %d %d %lu %d %d %.4f\n",variants[j].name,vol,n,got,err,calls,dt/1e6);fflush(stdout);
}
int main(int argc,char **argv) {
  int n=argc>1?atoi(argv[1]):10000;
  int turns=argc>2?atoi(argv[2]):3;
  assert(n>0&&n<=250000&&turns>0&&turns<100);
  char *tmp=getenv("TMPDIR");assert(tmp!=NULL&&chdir(tmp)==0);
  char name[]="bulk-audit.XXXXXX";assert(mkdtemp(name));
  int d=open(name,O_DIRECTORY|O_RDONLY);assert(d>=0);
  testgen(d);
  int fds[2]; char dirs[2][2]={"A","B"};
  for(int vol=0;vol<2;vol++){
    assert(!mkdirat(d,dirs[vol],0700));fds[vol]=openat(d,dirs[vol],O_DIRECTORY|O_RDONLY);
    for(int i=0;i<n;i++){char key[96];snprintf(key,96,"%0*llx.json",vol?32:64,(uint64_t)i*0x9e3779b185ebca87ULL);
     int f=openat(fds[vol],key,O_CREAT|O_EXCL|O_WRONLY,0600);assert(f>=0);
     assert(write(f,"synthetic",9)==9);close(f);}
  }
  for(int k=0;k<turns;k++){
    int count=sizeof(variants)/sizeof(variants[0]);
    for(int j=0;j<count;j++){int id=(k+j)%count;walk(fds[0],id,n,0);walk(fds[1],id,n,1);}
  }
  for(int vol=0;vol<2;vol++){
    for(int i=0;i<n;i++){char key[96];snprintf(key,96,"%0*llx.json",vol?32:64,(uint64_t)i*0x9e3779b185ebca87ULL);assert(!unlinkat(fds[vol],key,0));}
    close(fds[vol]);assert(!unlinkat(d,dirs[vol],AT_REMOVEDIR));
  }
  close(d);assert(!rmdir(name));
}
