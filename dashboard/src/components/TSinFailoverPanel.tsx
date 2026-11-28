import {
	Alert,
	AlertDescription,
	AlertIcon,
	Badge,
	Box,
	Button,
	FormControl,
	FormHelperText,
	FormLabel,
	HStack,
	Stack,
	Switch,
	Text,
	useToast,
} from "@chakra-ui/react";
import { Input } from "components/Input";
import { type FC, useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { fetch } from "service/http";

// TSinFailover is the T.Sin backup subscription: a subscription whose configs
// carry the countries while T.Sin is down, switched on by hand or by the
// panel after delay_minutes of T.Sin being down on a server.
export type TSinFailover = {
	sub_url: string;
	auto: boolean;
	delay_minutes: number;
	outbounds: number;
	outbounds_at: number;
	outbounds_error?: string;
	stable_minutes: number;
	servers: {
		target: string;
		name: string;
		on: boolean;
		since?: number;
		forced?: boolean;
		reported?: boolean;
		tunnel_up?: boolean;
	}[];
};

export const tsinFailoverOn = (view: TSinFailover | null) =>
	Boolean(view?.servers.some((server) => server.on));

export const TSinFailoverPanel: FC<{
	onChange?: (view: TSinFailover) => void;
}> = ({ onChange }) => {
	const { t } = useTranslation();
	const tt = (
		key: string,
		fallback: string,
		options?: Record<string, unknown>,
	) => t(key, { defaultValue: fallback, ...options }) as string;
	const toast = useToast();
	const [view, setView] = useState<TSinFailover | null>(null);
	const [subURL, setSubURL] = useState("");
	const [delay, setDelay] = useState("5");
	const [busy, setBusy] = useState(false);

	const show = useCallback(
		(next: TSinFailover) => {
			setView(next);
			setSubURL(next.sub_url ?? "");
			setDelay(String(next.delay_minutes || 5));
			onChange?.(next);
		},
		[onChange],
	);

	useEffect(() => {
		fetch<TSinFailover>("/core/tsin/failover")
			.then(show)
			.catch(() => undefined);
		const timer = window.setInterval(() => {
			fetch<TSinFailover>("/core/tsin/failover")
				.then(show)
				.catch(() => undefined);
		}, 30_000);
		return () => window.clearInterval(timer);
	}, [show]);

	const send = async (body: Record<string, unknown>, done?: string) => {
		if (busy) return;
		setBusy(true);
		try {
			const result = await fetch<TSinFailover>("/core/tsin/failover", {
				method: "POST",
				body,
			});
			show(result);
			if (done)
				toast({
					status: "success",
					isClosable: true,
					duration: 8000,
					title: done,
				});
		} catch (error: any) {
			toast({
				status: "error",
				isClosable: true,
				title: error?.data?.detail ?? String(error),
			});
		} finally {
			setBusy(false);
		}
	};

	const delayMinutes = Number.parseInt(delay, 10) || 5;
	const anyOn = tsinFailoverOn(view);
	const minutesAgo = (unix?: number) =>
		unix ? Math.max(0, Math.round((Date.now() / 1000 - unix) / 60)) : 0;

	return (
		<Stack spacing={4}>
			<Text fontSize="sm" opacity={0.85}>
				{tt(
					"tsin.failover.help",
					"When T.Sin is down, the countries can leave through the configs of another subscription instead. Users' links stay the same and they stay connected. Switching restarts Xray on that server once, a few seconds of reconnecting for its users.",
				)}
			</Text>

			<FormControl>
				<FormLabel fontSize="sm">
					{tt("tsin.failover.subURL", "Backup subscription link")}
				</FormLabel>
				<HStack>
					<Input
						dir="ltr"
						value={subURL}
						placeholder="https://…/sub/…"
						onChange={(event) => setSubURL(event.target.value)}
					/>
					<Button
						size="sm"
						flexShrink={0}
						isLoading={busy}
						onClick={() =>
							send(
								subURL.trim() === (view?.sub_url ?? "")
									? { action: "refresh" }
									: { sub_url: subURL.trim() },
								tt("tsin.failover.saved", "Backup subscription read"),
							)
						}
					>
						{subURL.trim() === (view?.sub_url ?? "") && view?.sub_url
							? tt("tsin.failover.refresh", "Read again")
							: tt("tsin.failover.save", "Save")}
					</Button>
				</HStack>
				<FormHelperText fontSize="xs">
					{view?.outbounds
						? tt(
								"tsin.failover.outbounds",
								"{{count}} configs read {{minutes}} minutes ago. The fastest working one is used, and a dead one is skipped by itself.",
								{
									count: view.outbounds,
									minutes: minutesAgo(view.outbounds_at),
								},
							)
						: tt("tsin.failover.noOutbounds", "No configs read yet.")}
				</FormHelperText>
				{view?.outbounds_error && (
					<Text fontSize="xs" color="red.400" mt={1}>
						{view.outbounds_error}
					</Text>
				)}
			</FormControl>

			<Box borderWidth="1px" borderRadius="md" p={3}>
				<HStack justify="space-between" align="start" spacing={3}>
					<Box>
						<Text fontWeight="semibold" fontSize="sm">
							{tt("tsin.failover.auto", "Switch by itself")}
						</Text>
						<Text fontSize="xs" opacity={0.8}>
							{tt(
								"tsin.failover.autoHelp",
								"After T.Sin has been down for {{delay}} minutes on a server, its countries move to the backup subscription; once T.Sin has worked for {{stable}} minutes in a row, they go back to T.Sin.",
								{ delay: delayMinutes, stable: view?.stable_minutes ?? 3 },
							)}
						</Text>
					</Box>
					<Switch
						isChecked={Boolean(view?.auto)}
						isDisabled={busy || !view?.outbounds}
						onChange={(event) =>
							send({ auto: event.target.checked, delay_minutes: delayMinutes })
						}
					/>
				</HStack>
				<HStack mt={3} spacing={2}>
					<Text fontSize="xs" flexShrink={0}>
						{tt("tsin.failover.delay", "Wait (minutes)")}
					</Text>
					<Input
						size="sm"
						maxW="80px"
						type="number"
						value={delay}
						onChange={(event) => setDelay(event.target.value)}
						onBlur={() => {
							if (view && delayMinutes !== view.delay_minutes) {
								send({ delay_minutes: delayMinutes });
							}
						}}
					/>
				</HStack>
			</Box>

			{view && view.servers.length > 0 && (
				<Stack spacing={2}>
					{view.servers.map((server) => (
						<HStack
							key={server.target}
							justify="space-between"
							borderWidth="1px"
							borderRadius="md"
							px={3}
							py={2}
							borderColor={server.on ? "orange.400" : undefined}
						>
							<Box>
								<Text fontSize="sm" fontWeight="semibold">
									{server.name}
								</Text>
								<Text fontSize="xs" opacity={0.8}>
									{!server.reported
										? tt(
												"tsin.failover.noReport",
												"No recent report from this server",
											)
										: server.tunnel_up
											? tt("tsin.failover.tsinUp", "T.Sin works")
											: tt("tsin.failover.tsinDown", "T.Sin is down")}
								</Text>
							</Box>
							<Badge colorScheme={server.on ? "orange" : "green"}>
								{server.on
									? tt(
											server.forced
												? "tsin.failover.onByHand"
												: "tsin.failover.onAuto",
											server.forced
												? "On backup (by hand) · {{minutes}} min"
												: "On backup · {{minutes}} min",
											{ minutes: minutesAgo(server.since) },
										)
									: tt("tsin.failover.onTSin", "On T.Sin")}
							</Badge>
						</HStack>
					))}
				</Stack>
			)}

			{anyOn && view?.servers.some((server) => server.on && server.forced) && (
				<Alert status="warning" borderRadius="md" fontSize="sm">
					<AlertIcon />
					<AlertDescription>
						{tt(
							"tsin.failover.forcedNote",
							"Turned on by hand, it stays on until you turn it off, even when T.Sin comes back.",
						)}
					</AlertDescription>
				</Alert>
			)}

			<HStack spacing={3}>
				<Button
					colorScheme="orange"
					flex={1}
					isLoading={busy}
					isDisabled={!view?.outbounds}
					onClick={() =>
						send(
							{ action: "on" },
							tt(
								"tsin.failover.turnedOn",
								"The countries now leave through the backup subscription.",
							),
						)
					}
				>
					{tt("tsin.failover.switchOn", "Switch to backup now")}
				</Button>
				<Button
					colorScheme="green"
					variant="outline"
					flex={1}
					isLoading={busy}
					isDisabled={!anyOn}
					onClick={() =>
						send(
							{ action: "off" },
							tt("tsin.failover.turnedOff", "The countries are back on T.Sin."),
						)
					}
				>
					{tt("tsin.failover.switchOff", "Back to T.Sin")}
				</Button>
			</HStack>
		</Stack>
	);
};
