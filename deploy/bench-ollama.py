"""Local-only, no model eviction or downloads. Prints timing and resource use."""
import json, time, urllib.request, statistics
opener=urllib.request.build_opener(urllib.request.ProxyHandler({}))
def call(path, body=None):
    return opener.open(urllib.request.Request('http://127.0.0.1:11434/api/'+path,
        None if body is None else json.dumps(body).encode(),{'Content-Type':'application/json'}),timeout=150)
model='qwen3.6:35b'
samples=[]
for i,topic in enumerate(['Go channel 与 Java BlockingQueue','Go context 取消与 Java Future.cancel','Go 接口与 Java interface']):
    payload=dict(model=model,stream=True,think=False,options=dict(num_ctx=16384,num_predict=500,temperature=0),
        messages=[dict(role='user',content=f'用中文比较{topic}，写出三点区别和一个常见误区，约三百字。')])
    start=time.perf_counter()
    first=None
    with call('chat',payload) as response:
        for line in response:
            data=json.loads(line)
            if 'error' in data:raise RuntimeError(data['error'])
            if data.get('message',{}).get('content') and first is None:
                first=time.perf_counter()-start
    elapsed=time.perf_counter()-start
    if not data.get('done') or first is None:raise RuntimeError('incomplete')
    rate=data['eval_count']*1e9/data['eval_duration']
    samples.append(rate)
    print(topic, 'first %.3fs total %.3fs load %.3fs tokens %d rate %.2f/s %s'%(
        first,elapsed,data['load_duration']/1e9,data['eval_count'],rate,data.get('done_reason','')),flush=True)
print('median %.2f tokens/s'%statistics.median(samples))
for m in json.load(call('ps'))['models']:
    if m['name']==model:print('runner',m.get('runner'),'model %.2f GiB GPU %.2f GiB'%(m['size']/2**30,m['size_vram']/2**30))
