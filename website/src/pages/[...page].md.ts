// Every page of the site as Markdown, at the page's address with `.md` on
// the end (/cli/ is also /cli.md, the landing page /index.md), for an agent
// that wants one page without its HTML. Each is generated at build time from
// the same source as the page (src/llms.ts), so the two cannot drift; links
// between pages go to the Markdown of the other page. llms.txt lists these
// addresses, and every HTML page names its own in a
// <link rel="alternate" type="text/markdown"> (src/routeData.ts).
import type { APIRoute, GetStaticPaths } from 'astro';
import { docSections, markdownURL, pageMarkdown, pageURL } from '../llms';

export const getStaticPaths: GetStaticPaths = async () =>
	(await docSections()).flatMap(({ pages }) => pages.map((page) => ({ params: { page: page.id }, props: { page } })));

export const GET: APIRoute = ({ props, site }) => {
	const base = site ?? new URL('https://apic.sh');
	const { page } = props;
	const lines = [`# ${page.data.title}`, '', `URL: ${pageURL(page.id, base)}`];
	if (page.data.description) lines.push('', page.data.description);
	lines.push('', pageMarkdown(page, base, markdownURL), '');
	return new Response(lines.join('\n'), { headers: { 'Content-Type': 'text/markdown; charset=utf-8' } });
};
