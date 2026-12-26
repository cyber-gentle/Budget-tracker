"""Optional Chromium test; start Spendly on localhost with a disposable DB.

Install Playwright and its Chromium browser before running this script.
"""
import os
import tempfile
import uuid
import time
from urllib.parse import urlsplit
from playwright.sync_api import sync_playwright, expect

base=os.environ.get('SPENDLY_TEST_URL','http://127.0.0.1:8096').rstrip('/')
assert urlsplit(base).hostname in {'127.0.0.1','localhost','::1'}, 'Use a disposable localhost test server.'

def predicate(fn, timeout=15):
    t=time.monotonic()+timeout
    while time.monotonic()<t:
        if fn(): return
        time.sleep(.15)
    raise AssertionError('Timed out waiting for browser state')

def signup(ctx):
    user='ledger'+uuid.uuid4().hex[:10]
    r=ctx.request.post(base+'/api/signup',form={'username':user,'email':user+'@example.test','name':'Ledger Example','password':'Synth-local-test-42!'},headers={'Accept':'application/json'})
    assert r.ok,r.text()
    return user

def save(page,note,amount=None):
    if amount: page.locator('#form-amount').fill(amount)
    page.locator('#form-note').fill(note)
    page.locator('#btn-submit-tx').press('Enter')

with sync_playwright() as p, tempfile.TemporaryDirectory() as profile:
    opts=dict(viewport={'width':390,'height':850},is_mobile=True,has_touch=True)
    ctx=p.chromium.launch_persistent_context(profile,**opts)
    signup(ctx)
    accounts=ctx.request.get(base+'/api/accounts').json()['accounts']
    account_id, to_id=[a['id'] for a in accounts[:2]]
    page=ctx.pages[0]
    assert page.goto(base+'/dashboard').ok
    date=page.evaluate('new Date().toLocaleDateString("sv-SE")')
    for note in ['Edit independently','Remove offline']:
        res=ctx.request.post(base+'/api/transactions',form={'account_id':account_id,'amount':'5.99','note':note,'category':'food','type':'expense','date':date})
        assert res.ok,res.text()
    page.reload()
    predicate(lambda: page.evaluate("!!localStorage.getItem('spendly-ledger-account') && !!navigator.serviceWorker.controller"))
    predicate(lambda: page.evaluate("""() => new Promise(resolve => {
        const db = indexedDB.open('spendly-ledger',1);
        db.onerror = () => resolve(false);
        db.onsuccess = () => {
            const req = db.result.transaction('ledger').objectStore('ledger').get(localStorage.getItem('spendly-ledger-account'));
            req.onsuccess = () => resolve(req.result?.data?.['/api/transactions']?.length === 2);
        };
    })"""))
    assert 'Ledger Example' not in page.request.get(base+'/offline-shell/dashboard').text()
    ctx.close()

    ctx=p.chromium.launch_persistent_context(profile,**opts)
    ctx.set_offline(True); page=ctx.pages[0]
    page.goto(base+'/dashboard')
    expect(page.get_by_text('Total balance',exact=True)).to_be_visible()
    expect(page.locator('#offline-ledger-status')).to_contain_text('Offline')
    page.locator('#btn-open-accounts').click()
    page.locator('#acc-name').fill('Phone Cash')
    page.locator('#acc-type').select_option('cash')
    page.locator('#acc-init-bal').fill('45')
    page.locator('#btn-submit-account').press('Enter')
    expect(page.locator('#account-rows').get_by_text('Phone Cash',exact=True)).to_be_visible()
    page.get_by_role('link',name='History').click()
    expect(page.get_by_role('heading',name='Transactions',exact=True)).to_be_visible()
    expect(page.get_by_text('Edit independently',exact=True)).to_be_visible()
    page.get_by_role('button',name='Add Transaction',exact=True).click()
    page.locator('#form-account').select_option(label='Phone Cash (₦45.00)')
    save(page,'Phone offline purchase','35.99')
    expect(page.get_by_text('Phone offline purchase',exact=True)).to_be_visible()
    page.get_by_text('Edit independently',exact=True).click()
    save(page,'Edited offline')
    expect(page.get_by_text('Edited offline',exact=True)).to_be_visible()
    page.get_by_text('Remove offline',exact=True).click()
    page.get_by_role('button',name='Delete this transaction').click()
    page.locator('#btn-confirm-delete').click()
    expect(page.get_by_text('Remove offline',exact=True)).to_have_count(0)
    assert page.evaluate('''async ({a,b,d}) => (await fetch('/api/accounts/transfer',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({from_account_id:a,to_account_id:b,date:d,amount:9.99,note:'Offline transfer'})})).status''',{'a':account_id,'b':to_id,'d':date})==201
    page.reload()
    expect(page.get_by_text('Phone offline purchase',exact=True)).to_be_visible()
    expect(page.get_by_text('Edited offline',exact=True)).to_be_visible()
    expect(page.locator('#offline-ledger-status')).to_have_text('Offline · 5 pending')

    # Give the first POST to the server, then drop its successful reply.
    replies=[]
    def lose_reply(route):
        res=route.fetch()
        assert res.ok,res.text()
        replies.append(res.status)
        route.abort()
    page.route('**/api/offline/sync',lose_reply,times=1)
    ctx.set_offline(False)
    predicate(lambda: page.evaluate('navigator.onLine') and replies==[200])
    expect(page.locator('#offline-ledger-status')).to_contain_text('5 pending')
    expect(page.locator('#offline-ledger-status')).to_be_hidden(timeout=23000)
    tx=page.request.get(base+'/api/transactions').json()
    assert sorted((r['note'],r['amount']) for r in tx)==[('Edited offline',5.99),('Phone offline purchase',35.99)],tx
    transfers=page.request.get(base+'/api/accounts/transfers').json()['transfers']
    assert len(transfers)==1 and transfers[0]['amount']==9.99,transfers
    last=page.request.get(base+'/api/accounts').json()['accounts']
    wallet=next(a for a in last if a['name']=='Phone Cash')
    assert abs(wallet['current_balance']-9.01)<0.0001 and any(r['note']=='Phone offline purchase' and r['account_id']==wallet['id'] for r in tx),(wallet,tx)
    # Force a server-side change while this phone retains the previous revision.
    page.reload()
    expect(page.get_by_text('Edited offline',exact=True)).to_be_visible()
    ctx.set_offline(True)
    page.reload()
    page.get_by_text('Edited offline',exact=True).click()
    save(page,'Another offline edit')
    expect(page.get_by_text('Another offline edit',exact=True)).to_be_visible()
    editing=next(r for r in tx if r['note']=='Edited offline')
    res=ctx.request.put(base+f"/api/transactions/{editing['id']}",form={'account_id':account_id,'amount':'5.99','note':'Changed on server','category':'food','type':'expense','date':date})
    assert res.ok,res.text()
    ctx.set_offline(False)
    expect(page.get_by_label('Offline changes that need review')).to_contain_text('changed on another device',timeout=12000)
    expect(page.get_by_text('Changed on server',exact=True)).to_be_visible()
    page.once('dialog',lambda d: d.accept())
    page.get_by_role('button',name='Discard device copy').click()
    expect(page.get_by_label('Offline changes that need review')).to_be_hidden()
    page.locator('form[action="/api/logout"] button').first.evaluate('el => el.form.requestSubmit()')
    page.wait_for_url(base+"/")
    predicate(lambda: page.evaluate("!localStorage.getItem('spendly-ledger-account')"))
    page.wait_for_load_state('load')
    ctx.set_offline(True)
    page.goto(base+'/transactions')
    expect(page.get_by_role('heading',name='Offline entries',exact=True)).to_be_visible()
    expect(page.get_by_text('Phone offline purchase',exact=True)).to_have_count(0)
    print('PASS: CSP enabled, normal pages offline, create/edit/delete/transfer, offline wallet with a dependent transaction, conflict review, logout isolation, and no duplicates after a lost response.')
    ctx.close()
