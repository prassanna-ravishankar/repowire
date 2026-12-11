// Wrangler bundles an imported .html file as its text (its default Text rule).
declare module "*.html" {
	const text: string;
	export default text;
}
