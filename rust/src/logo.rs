//! Draws the NetCombine logo at any size. Also used by the build script for the .ico file.
type Rgb = [f64; 3];
type Point = (f64, f64);

const CYAN: Rgb = [56.0, 189.0, 248.0];
const VIOLET: Rgb = [167.0, 139.0, 250.0];
const GREEN: Rgb = [34.0, 197.0, 94.0];

fn lerp(a: f64, b: f64, t: f64) -> f64 {
    a + (b - a) * t
}

fn mix(under: Rgb, over: Rgb, a: f64) -> Rgb {
    std::array::from_fn(|i| lerp(under[i], over[i], a.clamp(0.0, 1.0)))
}

fn smooth(e0: f64, e1: f64, x: f64) -> f64 {
    let t = ((x - e0) / (e1 - e0)).clamp(0.0, 1.0);
    t * t * (3.0 - 2.0 * t)
}

fn curve(p: [Point; 4]) -> Vec<Point> {
    (0..=28)
        .map(|i| {
            let t = f64::from(i) / 28.0;
            let u = 1.0 - t;
            let b = [u * u * u, 3.0 * u * u * t, 3.0 * u * t * t, t * t * t];
            (0..4).fold((0.0, 0.0), |s, k| (s.0 + b[k] * p[k].0, s.1 + b[k] * p[k].1))
        })
        .collect()
}

fn distance(p: Point, line: &[Point]) -> f64 {
    line.windows(2)
        .map(|w| {
            let (ab, ap) = ((w[1].0 - w[0].0, w[1].1 - w[0].1), (p.0 - w[0].0, p.1 - w[0].1));
            let len = ab.0 * ab.0 + ab.1 * ab.1;
            let t = if len > 1e-12 { ((ap.0 * ab.0 + ap.1 * ab.1) / len).clamp(0.0, 1.0) } else { 0.0 };
            (ap.0 - t * ab.0).hypot(ap.1 - t * ab.1)
        })
        .fold(f64::MAX, f64::min)
}

/// The logo as `size` x `size` RGBA pixels.
pub fn render(size: usize) -> Vec<u8> {
    const SAMPLES: usize = 4;
    let top = curve([(0.21, 0.28), (0.35, 0.28), (0.41, 0.48), (0.55, 0.50)]);
    let bottom = curve([(0.21, 0.72), (0.35, 0.72), (0.41, 0.52), (0.55, 0.50)]);
    let middle = [(0.19, 0.50), (0.56, 0.50)];
    let arrow = [[(0.52, 0.50), (0.79, 0.50)], [(0.65, 0.35), (0.80, 0.50)], [(0.65, 0.65), (0.80, 0.50)]];
    let aa = (1.3 / size as f64).max(0.012);
    let edge = |r: f64, d: f64| smooth(r + aa, r - aa, d);

    let pixel = |p: Point| -> (Rgb, f64) {
        // Rounded square.
        let q = ((p.0 - 0.5).abs() - 0.46 + 0.22, (p.1 - 0.5).abs() - 0.46 + 0.22);
        let sd = q.0.max(0.0).hypot(q.1.max(0.0)) + q.0.max(q.1).min(0.0) - 0.22;
        let alpha = smooth(aa, -aa, sd);
        if alpha <= 0.001 {
            return ([0.0; 3], 0.0);
        }
        // Near-black background with a soft cyan glow where the streams meet.
        let shade = ((p.0 * 0.6 + p.1 * 0.8) / 1.25).clamp(0.0, 1.0);
        let glow = (-((p.0 - 0.54).powi(2) + (p.1 - 0.5).powi(2)) * 11.0).exp();
        let mut c = mix([18.0, 18.0, 22.0], [6.0, 6.0, 8.0], shade);
        for (v, g) in c.iter_mut().zip([14.0, 56.0, 92.0]) {
            *v += g * glow;
        }
        let rim = smooth(0.018, 0.002, (sd + 0.016).abs()) * (1.15 - p.1 * 1.1).clamp(0.0, 1.0);
        for (i, (to, strength)) in [(140.0, 0.36), (210.0, 0.42), (255.0, 0.50)].into_iter().enumerate() {
            c[i] = lerp(c[i], to, rim * strength);
        }
        for (line, colour, width) in
            [(&top[..], CYAN, 0.044), (&bottom[..], VIOLET, 0.044), (&middle[..], GREEN, 0.046)]
        {
            let start = (p.0 - line[0].0).hypot(p.1 - line[0].1);
            c = mix(c, colour, edge(width, distance(p, line)).max(edge(0.056, start)));
        }
        let d = arrow.iter().map(|l| distance(p, l)).fold(f64::MAX, f64::min);
        c = mix(c, CYAN, smooth(0.095, 0.030, d) * 0.5);
        let white = ((p.0 - 0.5) / 0.3).clamp(0.0, 1.0);
        let hub = edge(0.068, (p.0 - 0.54).hypot(p.1 - 0.5));
        (mix(c, [lerp(196.0, 255.0, white), lerp(236.0, 255.0, white), 255.0], edge(0.050, d).max(hub)), alpha)
    };

    let mut out = Vec::with_capacity(size * size * 4);
    for y in 0..size {
        for x in 0..size {
            let (mut sum, mut alpha) = ([0.0; 3], 0.0);
            for s in 0..SAMPLES * SAMPLES {
                let at = |v: usize, k: usize| (v as f64 + (k as f64 + 0.5) / SAMPLES as f64) / size as f64;
                let (c, a) = pixel((at(x, s % SAMPLES), at(y, s / SAMPLES)));
                for i in 0..3 {
                    sum[i] += c[i] * a;
                }
                alpha += a;
            }
            out.extend(sum.map(|v| if alpha > 0.0 { (v / alpha).round() as u8 } else { 0 }));
            out.push((alpha / (SAMPLES * SAMPLES) as f64 * 255.0).round() as u8);
        }
    }
    out
}

/// One image of an .ico file: a bitmap header, the pixels bottom-up as BGRA, and an empty mask.
pub fn icon_image(size: usize) -> Vec<u8> {
    let mask = size.div_ceil(32) * 4 * size;
    let mut b = Vec::with_capacity(40 + size * size * 4 + mask);
    b.extend(40u32.to_le_bytes());
    b.extend((size as u32).to_le_bytes());
    b.extend((size as u32 * 2).to_le_bytes());
    b.extend([1, 0, 32, 0]);
    b.extend([0; 24]);
    for row in render(size).chunks(size * 4).rev() {
        for p in row.chunks(4) {
            b.extend([p[2], p[1], p[0], p[3]]);
        }
    }
    b.resize(b.len() + mask, 0);
    b
}

/// A complete .ico file.
#[allow(dead_code)] // only the build script needs it
pub fn ico(sizes: &[usize]) -> Vec<u8> {
    let images: Vec<_> = sizes.iter().map(|s| icon_image(*s)).collect();
    let mut b = vec![0, 0, 1, 0, sizes.len() as u8, 0];
    let mut offset = 6 + 16 * sizes.len();
    for (s, i) in sizes.iter().zip(&images) {
        b.extend([*s as u8, *s as u8, 0, 0, 1, 0, 32, 0]); // 256 is stored as 0
        b.extend((i.len() as u32).to_le_bytes());
        b.extend((offset as u32).to_le_bytes());
        offset += i.len();
    }
    b.extend(images.concat());
    b
}
