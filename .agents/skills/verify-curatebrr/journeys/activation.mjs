// SPDX-License-Identifier: GPL-2.0-or-later

import { check, editGroups, selectGroups, saveGroups } from "./settings.mjs"

export default async function ({page, context, api, upstream, capture, navigate, appURL, assert, restart}) {
  const sizes = [1440,1280,768,390]
  const resize = width => page.setViewportSize({width,height:width===390?844:900})
  const button = name => page.getByRole("button",{name,exact:true})
  const heading = name => page.getByRole("heading",{level:1,name,exact:true}).waitFor()
  const read = async () => (await api("GET","/api/groups")).json
  await resize(1440)
  const initial=await read()
  assert.equal(initial.active,true)
  if(initial.setupPending){
    assert.deepEqual(Object.values(initial.settings.sources).filter(Boolean),[])
    assert.deepEqual(Object.entries(initial.settings.groups).filter(([,v])=>v.enabled).map(([k])=>k),["refreshes"])
    await restart()
    await page.reload()
    await heading("What should curatebrr do?")
    assert.deepEqual(await read(),initial)
    await capture("chooser","Restart retained the minimal first-run defaults")
    await check(page,"Refreshes").focus()
    await page.keyboard.press("Space")
    await check(page,"Requests").check()
    assert.ok(await check(page,"Discover").isChecked())
    await resize(390)
    await capture("chooser-phone","Requests alone selects Discover without enabling a provider")
    await button("Continue").click()
    await heading("Connections")
    assert.equal((await read()).setupPending,false)
    await button("Add connection").click()
    const form = page.getByRole("dialog")
    await form.getByLabel("Kind",{exact:true}).selectOption("radarr")
    assert.ok(await check(form,"Requests").isChecked())
    assert.ok(!await check(form,"Refreshes").isChecked())
    await form.getByLabel("Name",{exact:true}).fill("Only movies")
    await form.getByLabel("URL",{exact:true}).fill(upstream.origin+"/radarr")
    await form.getByLabel("API key",{exact:true}).fill("fixture-key")
    await capture("uses","Only Requests will run for this Radarr")
    await button("Save connection").click()
    await form.waitFor({state:"hidden"})
    await restart()
    await page.goto(appURL+"/")
    await heading("Search")
    const saved=await read()
    assert.equal(saved.settings.groups.requests.options.discover,true)
    assert.deepEqual(Object.values(saved.settings.connections),[{requests:true,refreshes:false,playback:false,paused:false,recentlyAdded:false}])
    await capture("fallback","Search with no video provider or album connection")
    return
  }

  const home = await context.newPage()
  await home.goto(appURL+"/")
  await home.locator('img[src*="image.tmdb.org"]').first().waitFor()
  const before = await context.newPage()
  await before.goto(appURL+"/connections")
  const draft = await editGroups(before)
  await navigate("Connections")
  let form = await editGroups(page)
  await capture("options","Groups and independent options")
  await check(form,"TMDB images").uncheck()
  await saveGroups(page,form)
  await home.locator('img[src*="image.tmdb.org"]').first().waitFor({state:"detached"})
  const outside=[]
  home.on("request",r=>{if(new URL(r.url()).hostname==="image.tmdb.org")outside.push(r.url())})
  await home.setViewportSize({width:390,height:844})
  await home.getByRole("navigation",{name:"Primary"}).getByRole("link",{name:"Discover"}).click()
  await home.goBack()
  await home.locator("#home-new").waitFor()
  assert.deepEqual(outside,[])
  await home.close()
  await draft.getByRole("button",{name:"Save changes"}).click()
  await draft.getByRole("alert").waitFor()
  assert.equal((await read()).settings.sources.tmdbImages,false)
  await before.close()

  const paths = new Set()
  page.on("request",r=>{
    const path=new URL(r.url()).pathname
    if(path.includes("/api/"))paths.add(path.slice(path.indexOf("/api/")+5))
  })
  const headings=["Connections","Discover","Playing","Home","Activity","Home","Home","Home"]
  for(const mask of [7,3,6,5,1,2,4,0]){
    await resize(1440)
    await page.goto(appURL+"/connections")
    form=await editGroups(page)
    if(mask===7)await form.getByRole("button",{name:"Turn off Recently added everywhere"}).click()
    await selectGroups(form,mask)
    const saved=await saveGroups(page,form)
    assert.ok(Object.values(saved.settings.groups).every(g=>!g.options.recentlyAdded))
    for(const width of sizes){
      await resize(width)
      paths.clear()
      await page.goto(appURL+"/")
      await heading(headings[mask])
      if(mask&2) await page.locator(".monitor-link").waitFor({state:"attached"})
      if(mask&1) await page.getByText("Sinners",{exact:true}).first().waitFor({state:"attached"})
      const nav=await page.locator(".nav a").evaluateAll(links=>links.map(a=>new URL(a.href).pathname))
      for(const [route,bit] of [["/discover",1],["/search",1],["/requests",1],["/watching",2],["/stats",2],["/viewers",2],["/activity",4],["/mismatches",4]]){
        assert.equal(nav.includes(route),!!(mask&bit),mask+" "+route)
      }
      assert.ok(nav.includes("/connections")&&nav.includes("/account"))
      assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth>innerWidth),false)
      if(width===1280){
        await button("Collapse sidebar").focus()
        await page.keyboard.press("Enter")
        await button("Expand sidebar").waitFor()
      }
      await capture("groups-"+mask+"-"+width,headings[mask]+" with enabled controls only")
      if(width===390){
        await page.getByRole("button",{name:/^More/}).click()
        await page.keyboard.press("Escape")
        await page.locator(".workspace.menu-open").waitFor({state:"detached"})
      }
      for(const path of paths){
        if(!mask)assert.notEqual(path,"events")
        assert.notEqual(path,"recently-added")
        if(!(mask&1))assert.doesNotMatch(path,/^(requests|discover)/)
        if(!(mask&2))assert.doesNotMatch(path,/^(streams|plays|stats|people|viewers)/)
        if(!(mask&4))assert.doesNotMatch(path,/^(ui\/activity|mismatches|servers)/)
      }
      console.log(width,mask,nav.join(" "),[...paths].sort().join(" "))
    }
  }
  await page.goto(appURL+"/requests?requestId=disabled")
  await heading("Turned off")
  assert.ok(![...paths].some(path=>path.startsWith("requests/")))
  await capture("off-link","Disabled bookmark gives a route to Connections")
  await restart()
  assert.ok(Object.values((await read()).settings.groups).every(group=>!group.enabled))
}
