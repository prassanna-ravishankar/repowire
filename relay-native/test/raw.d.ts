// Vite's ?raw import: a file's text (push's tests read the D1 migrations).
declare module "*.sql?raw" {
	const text: string;
	export default text;
}
