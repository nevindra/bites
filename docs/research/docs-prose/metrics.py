import re,sys,statistics as st
def q(xs,p):
    xs=sorted(xs); return xs[min(len(xs)-1,int(p*len(xs)))] if xs else 0
def measure(path):
    t=open(path).read()
    t=re.sub(r'^---\n.*?\n---\n','',t,flags=re.S)           # frontmatter
    fences=re.findall(r'^(```|~~~).*?^\1',t,flags=re.S|re.M)
    codelines=0
    for m in re.finditer(r'^(```|~~~)[^\n]*\n(.*?)^\1',t,flags=re.S|re.M): codelines+=m.group(2).count('\n')
    first=re.search(r'^(```|~~~)',t,flags=re.M)
    pre=t[:first.start()] if first else t
    prose=re.sub(r'^(```|~~~).*?^\1','\n',t,flags=re.S|re.M)
    adr=len(re.findall(r'\]\([^)]*adr/',prose))+len(re.findall(r'\bADR \d{4}',prose))
    links=len(re.findall(r'\]\(',prose))
    heads=[l for l in prose.split('\n') if re.match(r'#{2,4} ',l)]
    def clean(s):
        s=re.sub(r'<[^>]+>',' ',s)                        # html/mdx tags
        s=re.sub(r'^:::.*$','',s,flags=re.M)
        s=re.sub(r'^!!!.*$','',s,flags=re.M)
        s=re.sub(r'\[([^\]]*)\]\([^)]*\)',r'\1',s)
        s=re.sub(r'`[^`]*`','X',s)
        s=s.replace('**','').replace('__','')
        return s
    def words(s): return len(clean(s).split())
    # paragraphs: blank-line separated blocks of prose lines (join hard wraps); skip headings, tables
    paras=[]
    for blk in re.split(r'\n\s*\n',prose):
        lines=[l for l in blk.split('\n') if l.strip() and not l.startswith('#') and not l.lstrip().startswith('|') and not l.startswith('<!--') and not re.match(r'\s*(:::|!!!|import |export )',l)]
        if not lines: continue
        # list items count as separate paras
        cur=[]
        for l in lines:
            if re.match(r'\s*([-*+]|\d+\.) ',l) and cur: paras.append(' '.join(cur)); cur=[]
            cur.append(l.strip())
        if cur: paras.append(' '.join(cur))
    paras=[clean(p) for p in paras]
    paras=[p for p in paras if len(p.split())>=3]
    text=' '.join(paras)
    W=len(text.split()) or 1
    sents=[]
    for p in paras:
        for s in re.split(r'(?<=[.!?:])\s+(?=[A-Z0-9X(])',p):
            if len(s.split())>=3: sents.append(len(s.split()))
    pl=[len(p.split()) for p in paras]
    you=len(re.findall(r"\b(you|your|you're|you'll|let's|we)\b",text,re.I))
    return dict(words=W,code=codelines,code_share=round(codelines/(codelines+len(paras)+1),2),
        s_med=st.median(sents) if sents else 0,s_p90=q(sents,.9),p_med=st.median(pl) if pl else 0,p_p90=q(pl,.9),
        paren=round(text.count('(')/W*1000,1),semi=round(text.count(';')/W*1000,1),
        links=round(links/W*1000,1),adr=round(adr/W*1000,1),you=round(you/W*1000,1),
        w_head=round(W/max(1,len(heads))),w_before_code=words(pre) if first else -1)
cols=['words','code','s_med','s_p90','p_med','p_p90','paren','semi','links','adr','you','w_head','w_before_code']
print(f"{'page':38}"+''.join(f'{c:>8}' for c in cols))
for p in sys.argv[1:]:
    m=measure(p); print(f"{p.split('/')[-1][:37]:38}"+''.join(f'{m[c]:>8}' for c in cols))
