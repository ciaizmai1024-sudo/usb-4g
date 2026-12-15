// Runs production app.js with just enough DOM to exercise the send handler.
const {readFileSync} = require('node:fs');
const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');

test('retries a lost response with the same key and allows an intentional new send', async () => {
  const nodes = new Map(), keys = [];
  const node = id => {
    if(!nodes.has(id))nodes.set(id,{value:'',append(){}});
    return nodes.get(id);
  };
  const attempts = new Set();
  let release;
  const network = new Promise((_, reject) => { release = reject; });
  const env = vm.createContext({
    document:{getElementById:node, addEventListener(){}, querySelectorAll:()=>[], createElement:node, documentElement:{}},
    window:{scrollTo(){},addEventListener(){}}, navigator:{}, Intl, Uint8Array, crypto:require('node:crypto').webcrypto,
    fetch:async (url, options) => {
      if(!url.endsWith('/sms/send'))throw Error('not part of send test');
      const key = options.headers['Idempotency-Key'];
      keys.push(key); attempts.add(key);
      // The first request reached the outbox; its response was lost.
      if(keys.length===1)return network;
      return {ok:true,json:async()=>({id:attempts.size})};
    },
  });
  vm.runInContext(readFileSync(__dirname+'/assets/app.js','utf8')+'\nstate.peer="10086";state.sendEnabled=true;\nrefresh=async()=>{};',env);
  const submit = () => node('compose-bar').onsubmit({preventDefault(){}});
  node('compose-text').value='offline test';
  const first=submit();
  await submit(); // keyboard or programmatic submission while in flight
  assert.equal(keys.length,1);
  release(new TypeError('connection reset'));
  await first;
  assert.equal(node('compose-text').value,'offline test');
  await submit();
  assert.equal(keys[1],keys[0]);
  assert.equal(attempts.size,1);
  assert.equal(node('compose-text').value,'');
  node('compose-text').value='offline test';
  await submit();
  assert.notEqual(keys[2],keys[1]);
  assert.equal(attempts.size,2);
});
