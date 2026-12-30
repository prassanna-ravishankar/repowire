import Policy, { policyMetadata } from "@/components/policy/Policy";

export const metadata = policyMetadata("terms");

export default function Page() {
  return <Policy page="terms" />;
}
